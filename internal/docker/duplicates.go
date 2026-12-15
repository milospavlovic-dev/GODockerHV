package docker

import (
	"context"
	"fmt"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// VMIdentity is what makes two VMs collide when both run: the same "Local
// IP" guest address, or the same MAC on the macvlan "Local network" (seen
// by the switch). The same MAC behind Docker's NAT or on the routed
// network collides with nothing.
type VMIdentity struct {
	Name    string
	Running bool
	LocalIP string
	LANMAC  string
	OnLAN   bool // attached to the macvlan network; Docker reports the MAC only while it runs
}

func (id VMIdentity) collides() bool {
	return id.LocalIP != "" || id.LANMAC != ""
}

func identityOf(c types.Container) VMIdentity {
	id := VMIdentity{Name: containerName(c), Running: c.State == "running", LocalIP: c.Labels[LabelLocalIP]}
	if c.NetworkSettings != nil {
		if ep := c.NetworkSettings.Networks[LANNetworkName]; ep != nil {
			id.OnLAN, id.LANMAC = true, strings.ToLower(ep.MacAddress)
		}
	}
	return id
}

// VMIdentities lists the host's VMs with their identity.
func VMIdentities(ctx context.Context, cli *client.Client) ([]VMIdentity, error) {
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	var out []VMIdentity
	for _, c := range list {
		if _, ok := sniffOSType(c.Mounts); ok {
			out = append(out, identityOf(c))
		}
	}
	return out, nil
}

// FindIdentity returns name's entry in ids. A stopped VM's MAC on the
// local network comes from its vm.json (metaMAC): Docker forgets it once
// the container has stopped.
func FindIdentity(ids []VMIdentity, name, metaMAC string) (VMIdentity, bool) {
	for _, id := range ids {
		if id.Name == name {
			if id.OnLAN && id.LANMAC == "" {
				id.LANMAC = strings.ToLower(metaMAC)
			}
			return id, true
		}
	}
	return VMIdentity{}, false
}

// Clash says why other, if it runs, must not run together with target;
// "" when they don't collide.
func Clash(target, other VMIdentity) string {
	if !other.Running || !target.collides() {
		return ""
	}
	switch {
	case target.LocalIP != "" && target.LocalIP == other.LocalIP:
		return "the same IP address " + target.LocalIP
	case target.LANMAC != "" && target.LANMAC == other.LANMAC:
		return "the same MAC address " + target.LANMAC + " on the local network"
	}
	return ""
}

// DuplicateOnHost refuses to start name while another VM with its identity
// runs on the same host. The app checks every host it knows; the autostart
// helper only knows its own.
func DuplicateOnHost(ctx context.Context, cli *client.Client, name, metaMAC string) error {
	ids, err := VMIdentities(ctx, cli)
	if err != nil {
		return err
	}
	target, ok := FindIdentity(ids, name, metaMAC)
	if !ok {
		return nil
	}
	for _, other := range ids {
		if other.Name == name {
			continue
		}
		if why := Clash(target, other); why != "" {
			return fmt.Errorf("%s with %s is running. Shut it down first", other.Name, why)
		}
	}
	return nil
}
