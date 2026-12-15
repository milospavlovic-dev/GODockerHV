package docker

import (
	"context"
	"fmt"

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
	if insp, err := cli.NetworkInspect(ctx, LANNetworkName, network.InspectOptions{}); err == nil {
		return insp.ID, nil
	} else if !client.IsErrNotFound(err) {
		return "", err
	}

	resp, err := cli.NetworkCreate(ctx, LANNetworkName, network.CreateOptions{
		Driver:  "macvlan",
		Options: map[string]string{"parent": parentIface},
	})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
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
		names = append(names, containerName(c))
	}
	return names, nil
}
