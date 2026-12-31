package docker

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
)

// StackLink puts a VM on one network of a compose stack on its host.
type StackLink struct {
	Stack   string `json:"stack"`
	Network string `json:"network"`
}

// StackNetworks lists the Docker networks compose made for a stack.
func StackNetworks(ctx context.Context, cli *client.Client, stack string) ([]string, error) {
	nets, err := cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", labelComposeProject+"="+stack)),
	})
	if err != nil {
		return nil, fmt.Errorf("listing the networks of stack %s: %w", stack, err)
	}
	names := make([]string, 0, len(nets))
	for _, n := range nets {
		names = append(names, n.Name)
	}
	sort.Strings(names)
	return names, nil
}

// staleNet is a network a container holds by an ID Docker no longer has.
type staleNet struct {
	again   bool // a network of that name exists now, with another ID
	compose bool // and compose made it
	old     *network.EndpointSettings
}

// staleNetworks lists the networks a container holds that no longer exist,
// or exist again with another ID. Docker makes its default bridge again,
// with a new ID, every time the daemon starts.
func staleNetworks(ctx context.Context, cli *client.Client, info types.ContainerJSON) (map[string]staleNet, error) {
	stale := map[string]staleNet{}
	if info.NetworkSettings == nil {
		return stale, nil
	}
	for netName, ep := range info.NetworkSettings.Networks {
		current, err := cli.NetworkInspect(ctx, netName, network.InspectOptions{})
		switch {
		case client.IsErrNotFound(err):
			stale[netName] = staleNet{old: ep}
		case err != nil:
			return nil, fmt.Errorf("inspecting network %s: %w", netName, err)
		case ep != nil && ep.NetworkID != "" && current.ID != ep.NetworkID:
			stale[netName] = staleNet{again: true, compose: current.Labels[labelComposeProject] != "", old: ep}
		}
	}
	return stale, nil
}

// ErrNetworkGone says that the network carrying a VM's own LAN address was
// deleted. Docker sets a MAC only when a container is created
// (NetworkConnect ignores it), so joining the network again would give the
// VM a new one: its container has to be made again instead.
var ErrNetworkGone = errors.New("its Docker network was deleted")

func checkOwnNetworks(name string, stale map[string]staleNet) error {
	for _, n := range []string{LANNetworkName, RoutedNetworkName} {
		if _, gone := stale[n]; gone {
			return fmt.Errorf("%s can't start with its MAC address: %w (%s). Start it from the dashboard of GODockerHV, which makes the network and the container again", name, ErrNetworkGone, n)
		}
	}
	return nil
}

// rejoinNetwork puts a container back on a network made again under the
// same name, with its fixed address.
func rejoinNetwork(ctx context.Context, cli *client.Client, netName, name string, old *network.EndpointSettings) error {
	ep := &network.EndpointSettings{}
	if old != nil {
		ep.IPAMConfig = old.IPAMConfig
	}
	if err := cli.NetworkConnect(ctx, netName, name, ep); err != nil {
		return fmt.Errorf("putting %s back on network %s: %w", name, netName, err)
	}
	return nil
}

func leaveNetwork(ctx context.Context, cli *client.Client, netName, name string) error {
	if err := cli.NetworkDisconnect(ctx, netName, name, false); err != nil && !isNotConnected(err) {
		return fmt.Errorf("taking %s off network %s: %w", name, netName, err)
	}
	return nil
}

// repairStaleNetworks takes a container off networks that are gone, and
// puts it back on a compose network made again under the same name.
func repairStaleNetworks(ctx context.Context, cli *client.Client, name string) error {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return fmt.Errorf("inspecting %s: %w", name, err)
	}
	stale, err := staleNetworks(ctx, cli, info)
	if err != nil {
		return err
	}
	if err := checkOwnNetworks(name, stale); err != nil {
		return err
	}
	for netName, sn := range stale {
		if err := leaveNetwork(ctx, cli, netName, name); err != nil {
			return err
		}
		if sn.again {
			if err := rejoinNetwork(ctx, cli, netName, name, sn.old); err != nil {
				return err
			}
		}
	}
	return nil
}

// SyncStackNetworks makes a VM container's stack networks match links:
// it leaves stack networks no link names and networks that no longer
// exist, and joins the linked ones that exist. Returns the linked
// networks that do not exist now (their stack is down).
//
// A network compose removed and made again has the same name and a new
// ID; a container still holding the old one cannot start ("network not
// found"), and can only leave it by name, not by the old ID.
func SyncStackNetworks(ctx context.Context, cli *client.Client, name string, links []StackLink) ([]string, error) {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("inspecting %s: %w", name, err)
	}
	stale, err := staleNetworks(ctx, cli, info)
	if err != nil {
		return nil, err
	}
	if err := checkOwnNetworks(name, stale); err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, l := range links {
		want[l.Network] = true
	}
	joined := map[string]bool{}
	var current map[string]*network.EndpointSettings
	if info.NetworkSettings != nil {
		current = info.NetworkSettings.Networks
	}
	for netName := range current {
		sn, isStale := stale[netName]
		if !isStale {
			n, err := cli.NetworkInspect(ctx, netName, network.InspectOptions{})
			if err != nil {
				return nil, fmt.Errorf("inspecting network %s: %w", netName, err)
			}
			if want[netName] || n.Labels[labelComposeProject] == "" {
				joined[netName] = true
				continue
			}
		}
		if err := leaveNetwork(ctx, cli, netName, name); err != nil {
			return nil, err
		}
		if sn.again && !sn.compose {
			if err := rejoinNetwork(ctx, cli, netName, name, sn.old); err != nil {
				return nil, err
			}
			joined[netName] = true
		}
	}
	var missing []string
	for _, l := range links {
		if joined[l.Network] {
			continue
		}
		err := cli.NetworkConnect(ctx, l.Network, name, &network.EndpointSettings{})
		switch {
		case err == nil:
			joined[l.Network] = true
		case client.IsErrNotFound(err):
			missing = append(missing, l.Network)
		default:
			return missing, fmt.Errorf("putting %s on network %s of stack %s: %w", name, l.Network, l.Stack, err)
		}
	}
	return missing, nil
}

// LeaveStack takes a VM container off a stack's networks, so compose can
// remove them (down, delete).
func LeaveStack(ctx context.Context, cli *client.Client, name, stack string) error {
	nets, err := StackNetworks(ctx, cli, stack)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range nets {
		errs = append(errs, leaveNetwork(ctx, cli, n, name))
	}
	return errors.Join(errs...)
}

func isNotConnected(err error) bool {
	return client.IsErrNotFound(err) || strings.Contains(err.Error(), "is not connected")
}
