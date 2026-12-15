package vm

import (
	"context"
	"fmt"
	"net"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

// portInUse checks actual host bind availability directly (no `ss` binary
// needed) — the same live check the bash app's port_in_use() shelled out
// for.
func portInUse(port uint16) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return true
	}
	ln.Close()
	return false
}

// SuggestPort mirrors the bash app's suggest_port(): start above the max
// port already configured for this guest port across every known VM (so a
// new VM doesn't collide with an existing one), then walk forward past any
// port a live bind check shows is actually in use (whether or not it
// belongs to a VM this app tracks). guestPort selects which of a VM's ports
// to compare against (8006=noVNC, 5900=raw VNC, 3389=RDP, 22=SSH).
func SuggestPort(ctx context.Context, cli *client.Client, guestPort uint16, base uint16) (uint16, error) {
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return 0, err
	}

	max := base
	for _, v := range vms {
		var p uint16
		switch guestPort {
		case 8006:
			p = v.VNCPort
		case 5900:
			p = v.VNCRawPort
		case 3389:
			p = v.RDPPort
		case 22:
			p = v.SSHPort
		}
		if p >= max {
			max = p + 1
		}
	}
	for portInUse(max) {
		max++
	}
	return max, nil
}

// ReassignTakenPorts gives req new host ports where another VM on its
// host already has them (or, on this machine, something else listens):
// host ports are the host's, not part of the guest's identity. It returns
// what changed, for the user.
func ReassignTakenPorts(ctx context.Context, cli *client.Client, node Node, req *CreateRequest) ([]string, error) {
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return nil, err
	}
	used := map[uint16]bool{}
	for _, v := range vms {
		if v.Name != req.Name {
			for _, p := range []uint16{v.VNCPort, v.VNCRawPort, v.RDPPort, v.SSHPort} {
				used[p] = true
			}
		}
	}
	var changed []string
	for _, p := range []struct {
		label       string
		port        *uint16
		guest, base uint16
	}{
		{"noVNC", &req.PortVNC, 8006, 8007},
		{"VNC", &req.PortVNCRaw, 5900, 5901},
		{"RDP", &req.PortRDP, 3389, 3390},
		{"SSH", &req.PortSSH, 22, 2223},
	} {
		if *p.port == 0 || (!used[*p.port] && !(node.IsLocal() && portInUse(*p.port))) {
			continue
		}
		port, err := SuggestPort(ctx, cli, p.guest, p.base)
		if err != nil {
			return nil, fmt.Errorf("picking a free %s port: %w", p.label, err)
		}
		changed = append(changed, fmt.Sprintf("%s port %d is taken on %s, it is %d now", p.label, *p.port, node.Name, port))
		*p.port = port
		used[port] = true
	}
	return changed, nil
}
