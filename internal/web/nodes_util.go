package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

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

// resolveVMNode finds the host a per-VM request is about: the one it names
// (?node=, or {node} in the console's path), which the dashboard always
// sends. Without it every host is asked, and a name that more than one of
// them has is refused: hosts run by their own GODockerHV can have VMs of
// the same name, and a Delete must never fall on the other one.
func (s *Server) resolveVMNode(r *http.Request, name string) (vm.Node, *client.Client, error) {
	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	want := r.PathValue("node")
	if want == "" {
		want = r.URL.Query().Get("node")
	}
	if want != "" {
		i := slices.IndexFunc(nodes, func(n vm.Node) bool { return n.Name == want })
		if i < 0 {
			return vm.Node{}, nil, fmt.Errorf("node %q not found", want)
		}
		nodes = nodes[i : i+1]
	}
	var found []vm.Node
	var foundCli *client.Client
	var unreachable []string
	for _, n := range nodes {
		cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
		if err != nil {
			unreachable = append(unreachable, n.Name)
			continue
		}
		if _, err := docker.GetVM(r.Context(), cli, name); err == nil {
			found = append(found, n)
			foundCli = cli
		}
	}
	switch {
	case len(found) == 1:
		return found[0], foundCli, nil
	case len(found) > 1:
		return vm.Node{}, nil, fmt.Errorf("both %s and %s have a VM named %q: say which one with ?node=", found[0].Name, found[1].Name, name)
	case len(unreachable) > 0:
		return vm.Node{}, nil, fmt.Errorf("VM %q not found on any reachable node (unreachable: %v)", name, unreachable)
	case want != "":
		return vm.Node{}, nil, fmt.Errorf("VM %q not found on %s", name, want)
	}
	return vm.Node{}, nil, fmt.Errorf("VM %q not found on any configured node", name)
}

// nameInUse says why name can't be given to a new VM on node, or "" if it
// can. A name must be free on every host that answers, not only on node:
// two VMs of one name are easy to mix up. With leftovers, a VM or disk folder left on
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

// createVM makes a new VM while holding its name: of two requests for one
// name, the second must not touch the files of the first. leftovers is as
// for nameInUse.
func (s *Server) createVM(ctx context.Context, node vm.Node, cli *client.Client, networks []vm.Network, req vm.CreateRequest, leftovers bool) (int, error) {
	unlock, err := s.holdVM(ctx, node, cli, req.Name, "setup")
	if err != nil {
		return http.StatusConflict, err
	}
	defer unlock()
	why, err := s.nameInUse(ctx, node, cli, req.Name, leftovers)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if why != "" {
		return http.StatusConflict, errors.New(why)
	}
	if _, err := vm.Create(ctx, cli, node, networks, req); err != nil {
		return http.StatusInternalServerError, err
	}
	return 0, nil
}
