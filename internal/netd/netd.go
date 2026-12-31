package netd

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/host"
)

// resyncEvery catches what no Docker event announces: a firewall reload
// dropping DOCKER-USER rules, an interface going away and coming back.
const resyncEvery = 30 * time.Second

const sysctlDir = "/proc/sys/net/ipv4/conf"

// Run reconciles once, then again on every container start/stop of a
// "Local IP" VM and every resyncEvery, until ctx ends. stateDir keeps the
// original sysctl values netd changed, across its own restarts.
func Run(ctx context.Context, cli *client.Client, stateDir string) error {
	if _, err := exec.LookPath("iptables"); err != nil {
		return fmt.Errorf("iptables not found in the image: rebuild the hypervisor image")
	}
	statePath := StatePath(stateDir)
	reconcile := func(why string) {
		if err := Reconcile(ctx, cli, statePath, docker.SharedAddressesFile); err != nil {
			log.Printf("reconcile (%s): %v", why, err)
		}
	}
	reconcile("start")

	tick := time.NewTicker(resyncEvery)
	defer tick.Stop()
	for {
		evs, errs := cli.Events(ctx, events.ListOptions{Filters: filters.NewArgs(
			filters.Arg("type", string(events.ContainerEventType)),
			filters.Arg("label", docker.LabelLocalIP),
		)})
	listen:
		for {
			select {
			case <-ctx.Done():
				return nil
			case ev := <-evs:
				switch ev.Action {
				case events.ActionStart, events.ActionDie, events.ActionDestroy:
					reconcile(string(ev.Action) + " " + ev.Actor.Attributes["name"])
				}
			case err := <-errs:
				log.Printf("docker events: %v", err)
				break listen
			case <-tick.C:
				reconcile("resync")
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(5 * time.Second):
		}
		reconcile("events reconnect")
	}
}

// StatePath is the file with the original sysctl values in stateDir.
func StatePath(stateDir string) string {
	return filepath.Join(stateDir, "sysctl.json")
}

// Reconcile brings the host in line with the running "Local IP" VMs and
// their shared addresses. A failed step is logged, the rest still runs,
// and the first failure is returned.
func Reconcile(ctx context.Context, cli *client.Client, statePath, sharedPath string) error {
	unlock, err := lockState(statePath)
	if err != nil {
		return err
	}
	defer unlock()
	ifaces, err := host.LocalIfaces()
	if err != nil {
		return err
	}
	entries, guests, err := runningEntries(ctx, cli, ifaces)
	if err != nil {
		return err
	}
	// The VMs' own addresses must not depend on this file.
	shared, err := loadShared(sharedPath)
	if err != nil {
		log.Printf("shared addresses left out: %v", err)
	}
	entries = append(entries, sharedEntries(shared, entries, ifaces)...)

	state := loadState(statePath)
	cur := readSysctl
	writes, next := PlanSysctls(SysctlWanted(entries, docker.RoutedBridgeName, cur, state), cur, state)
	for _, w := range writes {
		path := filepath.Join(sysctlDir, w.Key)
		if err := os.WriteFile(path, []byte(w.Value), 0o644); err != nil {
			log.Printf("setting %s=%s: %v", path, w.Value, err)
			continue
		}
		log.Printf("set %s=%s", path, w.Value)
	}
	if err := saveState(statePath, next); err != nil {
		log.Printf("saving %s: %v", statePath, err)
	}

	owned, err := readOwned()
	if err != nil {
		return err
	}
	cmds, err := Plan(entries, guests, docker.RoutedBridgeName, owned)
	if err != nil {
		return err
	}
	var failed error
	// The chain first: the DOCKER-USER rule jumping to it fails without it.
	// Its steps depend on each other (rules are deleted by position), so the
	// first failure ends them; the next pass plans again from what is there.
	for _, c := range PlanChain(ChainWanted(entries, guests, docker.RoutedBridgeName), owned.Chain, owned.ChainExists) {
		if err := run(ctx, c); err != nil {
			failed = err
			break
		}
	}
	for _, c := range cmds {
		if err := run(ctx, c); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// run runs one command and logs it. iptables waits for the xtables lock
// (-w) instead of failing while dockerd holds it.
func run(ctx context.Context, c []string) error {
	args := c[1:]
	if c[0] == "iptables" {
		args = append([]string{"-w"}, args...)
	}
	out, err := exec.CommandContext(ctx, c[0], args...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		log.Print(err)
		return err
	}
	log.Print(strings.Join(c, " "))
	return nil
}

// runningEntries lists the running "Local IP" VMs that can be routed;
// guests says whether any runs at all.
func runningEntries(ctx context.Context, cli *client.Client, ifaces []host.Iface) (entries []Entry, guests bool, err error) {
	list, err := cli.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(filters.Arg("label", docker.LabelLocalIP))})
	if err != nil {
		return nil, false, fmt.Errorf("listing Local IP containers: %w", err)
	}
	taken := map[string]string{}
	for _, c := range list {
		name := strings.TrimPrefix(firstOr(c.Names, c.ID), "/")
		ip := parseV4(c.Labels[docker.LabelLocalIP])
		gw := parseV4(c.Labels[docker.LabelLocalGateway])
		if ip == nil || gw == nil {
			log.Printf("%s: bad %s/%s labels, skipped", name, docker.LabelLocalIP, docker.LabelLocalGateway)
			continue
		}
		if other, dup := taken[ip.String()]; dup {
			log.Printf("%s: %s is already used by %s, skipped", name, ip, other)
			continue
		}
		up, err := host.FindUplink(ip, gw, ifaces)
		if err != nil {
			log.Printf("%s: %v, skipped", name, err)
			continue
		}
		taken[ip.String()] = name
		entries = append(entries, Entry{Name: name, IP: ip, Gateway: gw, Uplink: up})
	}
	return entries, len(list) > 0, nil
}

func readOwned() (Owned, error) {
	var o Owned
	out, err := exec.Command("ip", "-4", "route", "show", "table", "all", "proto", routeProto).Output()
	if err != nil {
		return o, fmt.Errorf("listing routes: %w", err)
	}
	o.Routes = ParseRoutes(string(out))
	out, err = exec.Command("ip", "-4", "rule", "show", "pref", rulePref).Output()
	if err != nil {
		return o, fmt.Errorf("listing rules: %w", err)
	}
	o.Rules = ParseRules(string(out))
	out, err = exec.Command("iptables", "-w", "-S", iptChain).Output()
	if err != nil {
		return o, fmt.Errorf("listing %s (is Docker's firewall running?): %w", iptChain, err)
	}
	o.IPTables = ParseIPTables(string(out))
	// The whole filter table, not `-S <chain>`: a missing chain is then
	// simply absent, instead of an error whose wording differs between
	// iptables versions and backends, and any failure is a real one.
	out, err = exec.Command("iptables", "-w", "-S").Output()
	if err != nil {
		return o, fmt.Errorf("listing the filter table: %w", err)
	}
	o.Chain, o.ChainExists = ParseChain(string(out)), ChainExists(string(out))
	return o, nil
}

func readSysctl(key string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(sysctlDir, key))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func loadState(path string) map[string]string {
	state := map[string]string{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &state); err != nil {
			log.Printf("%s is damaged, the original sysctl values in it are lost: %v", path, err)
		}
	}
	return state
}

// saveState replaces the file atomically: it holds the host's own sysctl
// values, which nothing else remembers.
func saveState(path string, state map[string]string) error {
	b, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, b)
}

func replaceFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func parseV4(s string) net.IP {
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() == nil || ip.To4().String() != s {
		return nil
	}
	return ip.To4()
}

func firstOr(names []string, fallback string) string {
	if len(names) > 0 {
		return names[0]
	}
	return fallback
}
