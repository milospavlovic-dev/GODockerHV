// Package autostart is `dockerhv autostart`, run as the godockerhv-autostart
// container (see docker.EnsureAutostart): after a host or Docker restart it
// starts the VMs that have an autostart order, one by one, waiting each
// one's delay before the next.
//
// Which VMs come back is decided like Docker's own `unless-stopped`: the
// ones that were running when Docker went down. While it runs it records
// the running VMs every few seconds in its state volume; Docker stops it
// together with the VMs, so the last record is the set from just before
// the shutdown, also after a crash or a power loss. A VM stopped by hand
// drops out of the record and stays stopped.
package autostart

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

const (
	recordEvery = 5 * time.Second
	metaWait    = 3 * time.Minute
)

// VM is one VM as the planner sees it.
type VM struct {
	Name    string
	Order   int
	Delay   int
	Running bool
	MAC     string // vm.json's network_mac
	Links   []docker.StackLink
	Unread  error // why its vm.json could not be read
}

// Plan returns the VMs to start, in order: ordered, recorded as running
// before Docker went down, not running now. Equal orders go by name.
func Plan(vms []VM, wasRunning map[string]bool) []VM {
	var out []VM
	for _, v := range vms {
		if v.Order > 0 && !v.Running && wasRunning[v.Name] {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// unread returns the VMs that ran before but whose order can't be read: they
// must not drop out of the record.
func unread(vms []VM, wasRunning map[string]bool) []VM {
	var out []VM
	for _, v := range vms {
		if v.Unread != nil && !v.Running && wasRunning[v.Name] {
			out = append(out, v)
		}
	}
	return out
}

type state struct {
	Running []string `json:"running"`
}

// Run starts what Plan says, then keeps the record up to date until ctx
// ends. stateDir is the helper's volume, hostRoot where the host's / is
// mounted.
func Run(ctx context.Context, cli *client.Client, stateDir, hostRoot string) error {
	statePath := filepath.Join(stateDir, "state.json")
	was := loadState(statePath)

	docker.SetLockHostRoot(hostRoot)
	vms, err := list(ctx, cli, hostRoot)
	// The disk or share with the VMs may be mounted a little after Docker
	// starts.
	giveUp := time.Now().Add(metaWait)
	for err != nil || (len(unread(vms, was)) > 0 && time.Now().Before(giveUp)) {
		if err != nil {
			log.Printf("listing VMs: %v", err)
		}
		if !sleep(ctx, recordEvery) {
			return nil
		}
		vms, err = list(ctx, cli, hostRoot)
	}

	// Until a planned VM is started it still counts as running in the
	// record, so a shutdown in the middle of the sequence doesn't lose it.
	pending := map[string]bool{}
	todo := Plan(vms, was)
	for _, v := range unread(vms, was) {
		log.Printf("not starting %s, its order is unknown: %v", v.Name, v.Unread)
		pending[v.Name] = true
	}
	var names []string
	for _, v := range todo {
		pending[v.Name] = true
		names = append(names, v.Name)
	}
	log.Printf("running before Docker stopped: %s; starting: %s", listOrNone(sortedNames(was)), listOrNone(names))
	record := func() {
		running, err := runningNames(ctx, cli)
		if err != nil {
			log.Printf("listing running VMs: %v", err)
			return
		}
		keepPending(running, pending)
		saveState(statePath, running)
	}
	record()

	for i, v := range todo {
		if ctx.Err() != nil {
			return nil
		}
		start(ctx, cli, v)
		delete(pending, v.Name)
		record()
		if i < len(todo)-1 && v.Delay > 0 {
			log.Printf("waiting %d s after %s", v.Delay, v.Name)
			if !sleep(ctx, time.Duration(v.Delay)*time.Second) {
				return nil
			}
		}
	}

	tick := time.NewTicker(recordEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			// No last record here: by now Docker may be stopping the VMs.
			return nil
		case <-tick.C:
			record()
		}
	}
}

// keepPending adds the VMs still waited for to the record. One that runs is
// waited for no longer: stopped later, it stays stopped.
func keepPending(running, pending map[string]bool) {
	for n := range pending {
		if running[n] {
			delete(pending, n)
		}
		running[n] = true
	}
}

func start(ctx context.Context, cli *client.Client, v VM) {
	name := v.Name
	// Only this host is known here; the app checks all of its hosts.
	if err := docker.DuplicateOnHost(ctx, cli, name, v.MAC); err != nil {
		log.Printf("not starting %s: %v", name, err)
		return
	}
	if missing, err := docker.SyncStackNetworks(ctx, cli, name, v.Links); err != nil {
		log.Printf("stack networks of %s: %v", name, err)
	} else if len(missing) > 0 {
		log.Printf("%s: stack networks not there (stack down): %s", name, strings.Join(missing, ", "))
	}
	for attempt := 1; attempt <= 3; attempt++ {
		held, locked, err := docker.VMLocked(ctx, cli, name)
		if err == nil && locked {
			err = held.Error(name)
		}
		if err == nil {
			err = docker.StartVM(ctx, cli, name)
		}
		if err == nil {
			log.Printf("started %s", name)
			return
		}
		log.Printf("starting %s (attempt %d): %v", name, attempt, err)
		if !sleep(ctx, recordEvery) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// list reads every VM's order from its vm.json, through hostRoot.
func list(ctx context.Context, cli *client.Client, hostRoot string) ([]VM, error) {
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return nil, err
	}
	var out []VM
	for _, v := range vms {
		entry := VM{Name: v.Name, Running: v.Status == "running"}
		if f := v.MetaFile(); f != "" {
			if data, err := docker.ReadMetaFile(filepath.Join(hostRoot, f)); err != nil {
				entry.Unread = err
			} else if data == nil {
				log.Printf("%s has no vm.json, so no autostart order", v.Name)
			} else {
				meta := docker.ParseMeta(data)
				entry.Order, entry.Delay, entry.MAC, entry.Links = meta.AutostartOrder, meta.AutostartDelay, meta.NetworkMAC, meta.StackLinks
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func runningNames(ctx context.Context, cli *client.Client) (map[string]bool, error) {
	states, err := docker.VMStates(ctx, cli)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for name, st := range states {
		if st == "running" {
			out[name] = true
		}
	}
	return out, nil
}

func loadState(path string) map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		log.Printf("reading %s: %v", path, err)
		return out
	}
	for _, n := range st.Running {
		out[n] = true
	}
	return out
}

func saveState(path string, running map[string]bool) {
	st := state{Running: sortedNames(running)}
	if st.Running == nil {
		st.Running = []string{}
	}
	data, _ := json.Marshal(st)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("writing %s: %v", tmp, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("writing %s: %v", path, err)
	}
}

func sortedNames(set map[string]bool) []string {
	var out []string
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
