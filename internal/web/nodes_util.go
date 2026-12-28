package web

import (
	"context"
	"fmt"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// resolveNode looks up a configured node by name — "" means the local node,
// matching CreateRequest.Node's "empty = This machine" convention.
func (s *Server) resolveNode(name string) (vm.Node, error) {
	if name == "" {
		name = vm.LocalNodeName
	}
	for _, n := range vm.LoadNodes(s.configPath, s.vmsDir) {
		if n.Name == name {
			return n, nil
		}
	}
	return vm.Node{}, fmt.Errorf("node %q not found", name)
}

// localNode returns this host and its Docker client.
func (s *Server) localNode() (vm.Node, *client.Client, error) {
	node, err := s.resolveNode("")
	if err != nil {
		return vm.Node{}, nil, err
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	return node, cli, err
}

// resolveVMNode finds which configured node has a container named name, by
// asking each node's own Docker daemon — the local node first (the
// overwhelmingly common case, and the only one that never costs a network
// round trip), then any remote nodes in configured order. Every per-VM
// handler (start/stop/modify/delete/snapshots/...) uses this instead of
// always assuming the local node's client, so none of the existing
// /api/vms/{name}/... routes ever had to change shape to say which node a
// VM is on — the answer comes from asking, not from the URL.
func (s *Server) resolveVMNode(ctx context.Context, name string) (vm.Node, *client.Client, error) {
	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	var unreachable []string
	for _, n := range nodes {
		cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
		if err != nil {
			unreachable = append(unreachable, n.Name)
			continue
		}
		if _, err := docker.GetVM(ctx, cli, name); err == nil {
			return n, cli, nil
		}
	}
	if len(unreachable) > 0 {
		return vm.Node{}, nil, fmt.Errorf("VM %q not found on any reachable node (unreachable: %v)", name, unreachable)
	}
	return vm.Node{}, nil, fmt.Errorf("VM %q not found on any configured node", name)
}

// nameInUse says why name can't be given to a new VM on node, or "" if it
// can. Per-VM actions find a VM by name alone (resolveVMNode takes the
// first host that has it), so a name must be free on every host that
// answers, not only on node. With leftovers, a VM or disk folder left on
// node by an earlier VM also counts: start.sh would boot its old disk.
func (s *Server) nameInUse(ctx context.Context, node vm.Node, cli *client.Client, name string, leftovers bool) (string, error) {
	taken, err := vm.NameTaken(ctx, cli, name)
	if err != nil {
		return "", err
	}
	if taken {
		return fmt.Sprintf("a VM named '%s' already exists on %s", name, node.Name), nil
	}
	found, _ := s.vmsNamed(ctx, []string{name})
	for _, e := range found {
		if e.Node != node.Name {
			return fmt.Sprintf("a VM named '%s' already exists on %s", name, e.Node), nil
		}
	}
	if !leftovers {
		return "", nil
	}
	for _, f := range []struct {
		root  string
		check func(context.Context, *client.Client, vm.Node, string) (bool, error)
	}{{node.VMsDir, vm.BookkeepingDirExists}, {node.DisksRoot, vm.DiskDirExists}} {
		if f.root == "" {
			continue
		}
		exists, err := f.check(ctx, cli, node, name)
		if err != nil {
			return "", err
		}
		if exists {
			return fmt.Sprintf("%s still has a folder %s/%s from an earlier VM: Recover it if Recover lists it, or delete that folder, or choose another name", node.Name, f.root, name), nil
		}
	}
	return "", nil
}
