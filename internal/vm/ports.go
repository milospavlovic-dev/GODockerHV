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

// hostPorts are the host ports of every VM on cli's host but except,
// whatever they are for: Docker publishes each only once.
func hostPorts(ctx context.Context, cli *client.Client, except string) (map[uint16]bool, error) {
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return nil, err
	}
	used := map[uint16]bool{}
	for _, v := range vms {
		if v.Name != except {
			for _, p := range []uint16{v.VNCPort, v.VNCRawPort, v.RDPPort, v.SSHPort, v.K8sAPIPort} {
				used[p] = true
			}
		}
	}
	return used, nil
}

// freePort is the first port from base on that is not in used and, on this
// machine, that nothing else listens on.
func freePort(used map[uint16]bool, base uint16, local bool) (uint16, error) {
	for p := base; p >= base; p++ { // until it wraps around
		if !used[p] && !(local && portInUse(p)) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port from %d on", base)
}

// SuggestPort finds a free host port for a new VM on node, from base on.
func SuggestPort(ctx context.Context, cli *client.Client, node Node, base uint16) (uint16, error) {
	used, err := hostPorts(ctx, cli, "")
	if err != nil {
		return 0, err
	}
	return freePort(used, base, node.IsLocal())
}

// ReassignTakenPorts gives req new host ports where another VM on its
// host already has them (or, on this machine, something else listens):
// host ports are the host's, not part of the guest's identity. It returns
// what changed, for the user.
func ReassignTakenPorts(ctx context.Context, cli *client.Client, node Node, req *CreateRequest) ([]string, error) {
	used, err := hostPorts(ctx, cli, req.Name)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, p := range []struct {
		label string
		port  *uint16
		base  uint16
	}{
		{"noVNC", &req.PortVNC, 8007},
		{"VNC", &req.PortVNCRaw, 5901},
		{"RDP", &req.PortRDP, 3390},
		{"SSH", &req.PortSSH, 2223},
		{"Kubernetes API", &req.PortK8sAPI, 6443},
	} {
		if *p.port == 0 {
			continue
		}
		if !used[*p.port] && !(node.IsLocal() && portInUse(*p.port)) {
			used[*p.port] = true
			continue
		}
		port, err := freePort(used, p.base, node.IsLocal())
		if err != nil {
			return nil, fmt.Errorf("picking a free %s port: %w", p.label, err)
		}
		changed = append(changed, fmt.Sprintf("%s port %d is taken on %s, it is %d now", p.label, *p.port, node.Name, port))
		*p.port = port
		used[port] = true
	}
	return changed, nil
}
