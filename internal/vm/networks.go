package vm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"dockerhv/internal/docker"
)

// LANNetworkName is the built-in network offering direct physical-LAN
// visibility via a Docker macvlan network on the host's primary wired
// interface (see detectLANInterface). Like "Docker", it's synthesized fresh
// by LoadNetworks on every call, never read back from networks.json.
const LANNetworkName = "Local network"

// LocalIPNetworkName is the built-in network giving a VM a static address
// in one of the host's own networks, routed and proxy-ARPed by the host so
// the host itself reaches it too (unlike LANNetworkName's macvlan). Local
// node only; synthesized by LoadNetworks like the other builtins.
const LocalIPNetworkName = "Local IP"

// Network is a named virtual network VMs can be assigned to so their guest
// OSes can reach each other via an extra QEMU socket/multicast NIC (see
// render.Data.PeerMcastAddr/PeerMcastPort), or reach the physical LAN
// directly (render.Data.LANEnabled). "Docker" is the built-in default
// meaning "no extra NIC" — today's isolated-per-VM SLIRP-only behavior.
type Network struct {
	Name      string `json:"name"`
	McastAddr string `json:"mcast_addr"`
	McastPort int    `json:"mcast_port"`
	Builtin   bool   `json:"builtin"`
	Iface     string `json:"iface,omitempty"` // host interface backing LANNetworkName
}

// NetworksPath returns the path to networks.json, a sibling of config.json.
func NetworksPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "networks.json")
}

// LoadNetworks reads networks.json for user-created custom networks, then
// always synthesizes both built-in entries fresh: "Docker" unconditionally,
// and LANNetworkName only if a suitable host interface is currently
// detected. Neither builtin is ever read back from the file — recomputing
// them on every call (rather than caching what create/delete happened to
// persist once) means a detached/redetected LAN interface is reflected
// immediately instead of going stale.
func LoadNetworks(path string) []Network {
	stored, _ := readCustomNetworks(path)
	return withBuiltins(stored)
}

func readCustomNetworks(path string) ([]Network, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var stored []Network
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("%s is damaged, so it is left as it is (fix or remove it): %w", path, err)
	}
	return stored, nil
}

var networksMu sync.Mutex

// UpdateNetworks runs fn on the networks and saves what it returns, under
// a lock shared with every other change to networks.json (this process and,
// through flock, another app using the same config). A file that does not
// parse stops the change instead of being read as empty, which would save
// a list without every other custom network.
func UpdateNetworks(path string, fn func([]Network) ([]Network, error)) error {
	networksMu.Lock()
	defer networksMu.Unlock()
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opening lock for %s: %w", path, err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("locking %s: %w", path, err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	stored, err := readCustomNetworks(path)
	if err != nil {
		return err
	}
	nets, err := fn(withBuiltins(stored))
	if err != nil {
		return err
	}
	return SaveNetworks(path, nets)
}

func withBuiltins(stored []Network) []Network {
	nets := []Network{{Name: "Docker", Builtin: true}}
	for _, n := range stored {
		if !n.Builtin {
			nets = append(nets, n)
		}
	}
	if iface := detectLANInterface(); iface != "" {
		nets = append(nets, Network{Name: LANNetworkName, Builtin: true, Iface: iface})
	}
	nets = append(nets, Network{Name: LocalIPNetworkName, Builtin: true})
	return nets
}

// SaveNetworks persists only genuinely custom (non-builtin) networks —
// both builtins are synthesized fresh by LoadNetworks and must never round-trip
// through the file, or a stale LAN interface would stick forever.
func SaveNetworks(path string, nets []Network) error {
	custom := make([]Network, 0, len(nets))
	for _, n := range nets {
		if !n.Builtin {
			custom = append(custom, n)
		}
	}
	data, err := json.MarshalIndent(custom, "", "  ")
	if err != nil {
		return err
	}
	// A new file renamed into place: a reader never sees it half written.
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	return nil
}

// detectLANInterface returns the host's primary wired network interface
// (the default route's device, excluding WiFi), or "" if none is suitable.
// WiFi is excluded because macvlan generally doesn't work over 802.11 —
// most AP/driver combinations drop frames from a MAC that never associated
// with the AP.
//
// If the default route is a bridge (e.g. a manually configured br0 with the
// real NIC enslaved to it), this deliberately returns the bridge itself,
// NOT the underlying physical port — a netdev can only have one rx_handler
// registered at a time, and the bridge already claims that role on its
// slave port, so macvlan on the slave fails with EBUSY ("device or resource
// busy", confirmed live). macvlan on the bridge device itself is the
// correct, standard pattern in this situation.
func detectLANInterface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()

	iface := ""
	sc := bufio.NewScanner(f)
	sc.Scan() // header line
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		if fields[1] == "00000000" { // default route (0.0.0.0/0)
			iface = fields[0]
			break
		}
	}
	if iface == "" {
		return ""
	}
	if _, err := os.Stat("/sys/class/net/" + iface + "/wireless"); err == nil {
		return "" // WiFi — excluded
	}
	return iface
}

// remoteNetworksCmd prints the networks.json of the GODockerHV installed on
// a remote host, nothing when it has none.
var remoteNetworksCmd = InInstall(`cat "$d/networks.json" 2>/dev/null`) + " || true"

// RemoteNetworks returns the custom networks the GODockerHV installed on a
// remote host made (a cluster made there keeps its network only in that
// host's networks.json).
func RemoteNetworks(ctx context.Context, sshHost, password string) ([]Network, error) {
	out, err := docker.RunSSHCommand(ctx, sshHost, password, remoteNetworksCmd)
	if err != nil {
		return nil, err
	}
	return parseRemoteNetworks(out), nil
}

// parseRemoteNetworks keeps only valid custom entries: the multicast address
// and port land unescaped in start.sh, the name in the dashboard.
func parseRemoteNetworks(out string) []Network {
	var stored []Network
	if strings.TrimSpace(out) == "" || json.Unmarshal([]byte(out), &stored) != nil {
		return nil
	}
	var nets []Network
	for _, n := range stored {
		if n.Builtin || ValidateName(n.Name) != nil || ValidateMcastAddr(n.McastAddr) != nil || ValidateMcastPort(n.McastPort) != nil {
			continue
		}
		nets = append(nets, Network{Name: n.Name, McastAddr: n.McastAddr, McastPort: n.McastPort})
	}
	return nets
}

// MergeNetworks returns base with the networks of extra whose name base
// lacks, placed after base's custom networks; base wins on a name clash.
func MergeNetworks(base, extra []Network) []Network {
	have := map[string]bool{}
	for _, n := range base {
		have[n.Name] = true
	}
	var add []Network
	for _, n := range extra {
		if !have[n.Name] {
			have[n.Name] = true
			add = append(add, n)
		}
	}
	if len(add) == 0 {
		return base
	}
	at := len(base)
	for i, n := range base {
		if n.Builtin && n.Name != "Docker" {
			at = i
			break
		}
	}
	out := append([]Network{}, base[:at]...)
	out = append(out, add...)
	return append(out, base[at:]...)
}

// CheckNetworkKnown refuses a network that is not in networks. Without it a
// VM made for a network nobody here knows would quietly come up without that
// NIC (a cluster node would drop out of its cluster).
func CheckNetworkKnown(networks []Network, name, nodeName string) error {
	if name == "" || name == "Docker" {
		return nil
	}
	for _, n := range networks {
		if n.Name == name {
			return nil
		}
	}
	return fmt.Errorf("network %s is not known on %s: neither this app nor that host's GODockerHV has it", name, nodeName)
}
