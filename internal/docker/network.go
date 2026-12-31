package docker

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
)

// LANNetworkName is the fixed Docker network name backing GODockerHV's
// "Local network" VM option — one macvlan network per host, shared by every
// VM assigned to it.
const LANNetworkName = "godockerhv-lan"

// EnsureLANNetwork returns the ID of the macvlan network bridging VM guests
// onto parentIface, creating it if it doesn't already exist. No IPAM config
// is set — Docker assigns its own unrelated internal pool, which is fine
// here since the container's own macvlan-assigned IP is never used (it's
// only a bridge member; the guest's own DHCP-negotiated IP over the bridged
// tap is what matters).
func EnsureLANNetwork(ctx context.Context, cli *client.Client, parentIface string) (string, error) {
	return ensureLAN(ctx, cli, parentIface, IsEthernet(parentIface), cardWorks)
}

var lanMu sync.Mutex

// ensureLAN keeps the network on its card for as long as that card works,
// whatever has the default route now (a VPN, a second card).
func ensureLAN(ctx context.Context, cli *client.Client, parentIface string, usable bool, works func(string) bool) (string, error) {
	lanMu.Lock()
	defer lanMu.Unlock()
	insp, err := cli.NetworkInspect(ctx, LANNetworkName, network.InspectOptions{})
	if client.IsErrNotFound(err) {
		if !usable {
			return "", fmt.Errorf("\"Local network\" needs a network card, and the default route goes through %s: disconnect the VPN and try again", parentIface)
		}
		return createMacvlan(ctx, cli, LANNetworkName, parentIface)
	}
	if err != nil {
		return "", err
	}
	old := insp.Options["parent"]
	if old == "" || old == parentIface || works(old) {
		return insp.ID, nil
	}
	if !usable {
		return "", fmt.Errorf("the network card of \"Local network\", %s, can't be used now, and %s can't take its place", old, parentIface)
	}
	// Stopped VMs get the new network when they start (ErrNetworkGone).
	if len(insp.Containers) > 0 {
		return "", fmt.Errorf("the host's network card is %s now, but \"Local network\" still uses %s: stop the VMs on it and try again", parentIface, old)
	}
	ctx = context.WithoutCancel(ctx)
	if err := cli.NetworkRemove(ctx, insp.ID); err != nil {
		return "", fmt.Errorf("moving \"Local network\" from %s to %s: %w", old, parentIface, err)
	}
	return createMacvlan(ctx, cli, LANNetworkName, parentIface)
}

// cardWorks says whether a macvlan on this network card of this machine
// works: it is connected and not a port of a bridge or bond.
func cardWorks(iface string) bool {
	if !IsEthernet(iface) {
		return false
	}
	if _, err := os.Lstat("/sys/class/net/" + iface + "/master"); err == nil {
		return false
	}
	state, err := os.ReadFile("/sys/class/net/" + iface + "/operstate")
	if err != nil {
		return false
	}
	s := strings.TrimSpace(string(state))
	return s != "down" && s != "lowerlayerdown" && s != "notpresent"
}

func createMacvlan(ctx context.Context, cli *client.Client, name, parentIface string) (string, error) {
	resp, err := cli.NetworkCreate(ctx, name, network.CreateOptions{
		Driver:  "macvlan",
		Options: map[string]string{"parent": parentIface},
	})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// IsEthernet says whether iface of this machine is a network card or a
// bridge, not a VPN's tunnel.
func IsEthernet(iface string) bool {
	kind, err := os.ReadFile("/sys/class/net/" + iface + "/type")
	if err != nil || strings.TrimSpace(string(kind)) != "1" {
		return false
	}
	_, err = os.Stat("/sys/class/net/" + iface + "/tun_flags")
	return err != nil
}

// RoutedNetworkName is the Docker network behind GODockerHV's "Local IP"
// option: a bridge in routed gateway mode (no NAT), shared by every such VM.
// Docker's own transit subnet on it is never used; the guest's static LAN
// address is routed onto RoutedBridgeName by internal/netd.
const (
	RoutedNetworkName = "godockerhv-routed"
	RoutedBridgeName  = "dhv-routed"
)

// Container labels carrying a "Local IP" VM's guest address and gateway —
// what internal/netd reads to set up the host side.
const (
	LabelLocalIP      = "godockerhv.localip"
	LabelCluster      = "godockerhv.cluster" // the k8s cluster a VM is a node of
	LabelLocalGateway = "godockerhv.localgw"
)

// EnsureRoutedNetwork returns the ID of RoutedNetworkName, creating it if
// it doesn't exist yet.
func EnsureRoutedNetwork(ctx context.Context, cli *client.Client) (string, error) {
	if insp, err := cli.NetworkInspect(ctx, RoutedNetworkName, network.InspectOptions{}); err == nil {
		return insp.ID, nil
	} else if !client.IsErrNotFound(err) {
		return "", err
	}
	resp, err := cli.NetworkCreate(ctx, RoutedNetworkName, network.CreateOptions{
		Driver: "bridge",
		Options: map[string]string{
			"com.docker.network.bridge.name":                 RoutedBridgeName,
			"com.docker.network.bridge.gateway_mode_ipv4":    "routed",
			"com.docker.network.bridge.enable_ip_masquerade": "false",
		},
	})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// ContainersWithLocalIP names the containers, running or not, labeled with
// this "Local IP" guest address.
func ContainersWithLocalIP(ctx context.Context, cli *client.Client, ip string) ([]string, error) {
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", LabelLocalIP+"="+ip))})
	if err != nil {
		return nil, fmt.Errorf("listing containers with %s: %w", ip, err)
	}
	var names []string
	for _, c := range list {
		if isNew(c) {
			continue
		}
		names = append(names, containerName(c))
	}
	return names, nil
}
