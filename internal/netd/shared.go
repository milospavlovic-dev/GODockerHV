package netd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"sort"
	"syscall"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/host"
)

// lockState keeps the netd loop and a set-shared/remove-shared run (another
// process in the same container) from changing the host at the same time.
func lockState(statePath string) (func(), error) {
	f, err := os.OpenFile(statePath+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the state lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("locking the state: %w", err)
	}
	return func() { f.Close() }, nil
}

func loadShared(path string) ([]docker.SharedAddress, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var list []docker.SharedAddress
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return list, nil
}

func updateShared(statePath, path string, fn func([]docker.SharedAddress) []docker.SharedAddress) error {
	unlock, err := lockState(statePath)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := loadShared(path)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(fn(list), "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, b)
}

// SetShared adds the shared address in arg (docker.SharedAddress as JSON),
// or replaces the one with the same IP, and applies it.
func SetShared(ctx context.Context, cli *client.Client, statePath, path, arg string) error {
	var a docker.SharedAddress
	if err := json.Unmarshal([]byte(arg), &a); err != nil {
		return fmt.Errorf("reading the shared address: %w", err)
	}
	if parseV4(a.IP) == nil {
		return fmt.Errorf("%q is not an IPv4 address", a.IP)
	}
	if err := updateShared(statePath, path, func(list []docker.SharedAddress) []docker.SharedAddress {
		return withShared(list, a)
	}); err != nil {
		return err
	}
	return applied(Reconcile(ctx, cli, statePath, path))
}

// RemoveShared drops the shared address ip and its host side.
func RemoveShared(ctx context.Context, cli *client.Client, statePath, path, ip string) error {
	if err := updateShared(statePath, path, func(list []docker.SharedAddress) []docker.SharedAddress {
		return withoutShared(list, ip)
	}); err != nil {
		return err
	}
	return applied(Reconcile(ctx, cli, statePath, path))
}

func applied(err error) error {
	if err != nil {
		return fmt.Errorf("saved, but not applied yet (tried again every %s): %w", resyncEvery, err)
	}
	return nil
}

func withShared(list []docker.SharedAddress, a docker.SharedAddress) []docker.SharedAddress {
	list = append(withoutShared(list, a.IP), a)
	sort.Slice(list, func(i, j int) bool {
		return slices.Compare(net.ParseIP(list[i].IP).To16(), net.ParseIP(list[j].IP).To16()) < 0
	})
	return list
}

func withoutShared(list []docker.SharedAddress, ip string) []docker.SharedAddress {
	out := []docker.SharedAddress{}
	for _, a := range list {
		if a.IP != ip {
			out = append(out, a)
		}
	}
	return out
}

// sharedEntries turns the shared addresses into entries like a VM's own:
// each while at least one of its VMs runs, leaving through that VM's
// gateway. A VM's own address always wins over a shared one.
func sharedEntries(shared []docker.SharedAddress, vms []Entry, ifaces []host.Iface) []Entry {
	byName := map[string]Entry{}
	taken := map[string]string{}
	for _, e := range vms {
		byName[e.Name] = e
		taken[e.IP.String()] = e.Name
	}
	var out []Entry
	for _, a := range shared {
		ip := parseV4(a.IP)
		if ip == nil {
			log.Printf("shared address %q is not an IPv4 address, skipped", a.IP)
			continue
		}
		var member *Entry
		for _, name := range a.VMs {
			if e, ok := byName[name]; ok {
				member = &e
				break
			}
		}
		if member == nil {
			continue
		}
		if other, dup := taken[a.IP]; dup {
			log.Printf("shared address %s is already used by %s, skipped", a.IP, other)
			continue
		}
		up, err := host.FindUplink(ip, member.Gateway, ifaces)
		if err != nil {
			log.Printf("shared address %s: %v, skipped", a.IP, err)
			continue
		}
		taken[a.IP] = "another shared address"
		out = append(out, Entry{Name: "shared " + a.IP, IP: ip, Gateway: member.Gateway, Uplink: up})
	}
	return out
}
