package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// handleSetAutostart is the table's checkbox. Where the host can run the
// autostart helper, ticking it puts the VM last in the host's start order;
// a remote host without GODockerHV keeps Docker's `unless-stopped`.
func (s *Server) handleSetAutostart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	node, cli, err := s.resolveVMNode(r.Context(), name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := s.setAutostart(r.Context(), node, cli, name, body.Enabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setAutostart turns a VM's start with the host on or off: Docker's
// restart policy where the host has no autostart helper, otherwise its
// place in the host's start order (a new one goes last).
func (s *Server) setAutostart(ctx context.Context, node vm.Node, cli *client.Client, name string, enabled bool) error {
	exe, ordered, err := s.autostartBinary(ctx, node)
	if err != nil {
		return err
	}
	if !ordered {
		return docker.SetAutostart(ctx, cli, name, enabled)
	}
	vms, err := s.nodeVMs(ctx, node, cli)
	if err != nil {
		return err
	}
	order, delay, last, others := 0, 0, 0, false
	for _, v := range vms {
		if v.Name == name {
			order, delay = v.AutostartOrder, v.AutostartDelay
			continue
		}
		if v.AutostartOrder > 0 {
			others = true
			last = max(last, v.AutostartOrder)
		}
	}
	switch {
	case !enabled:
		order, delay = 0, 0
	case order == 0:
		order, delay = last+1, 0
	}
	return s.applyAutostart(ctx, node, cli, exe, map[string][2]int{name: {order, delay}}, others || order > 0)
}

// handleSaveAutostartOrder is the Autostart dialog: the host's VMs to start
// with it, in order, each with the seconds to wait before the next.
func (s *Server) handleSaveAutostartOrder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Node string `json:"node"`
		VMs  []struct {
			Name  string `json:"name"`
			Delay int    `json:"delay"`
		} `json:"vms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	exe, ordered, err := s.autostartBinary(r.Context(), node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ordered {
		http.Error(w, "an autostart order on "+node.Name+" needs GODockerHV installed there (the helper runs that host's own binary)", http.StatusBadRequest)
		return
	}
	vms, err := s.nodeVMs(r.Context(), node, cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	onNode := map[string]bool{}
	for _, v := range vms {
		onNode[v.Name] = true
	}
	want := map[string][2]int{}
	for i, e := range body.VMs {
		if !onNode[e.Name] {
			http.Error(w, fmt.Sprintf("VM %q is not on %s", e.Name, node.Name), http.StatusBadRequest)
			return
		}
		if _, dup := want[e.Name]; dup {
			http.Error(w, fmt.Sprintf("VM %q is listed twice", e.Name), http.StatusBadRequest)
			return
		}
		if err := vm.ValidateAutostart(i+1, e.Delay); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		want[e.Name] = [2]int{i + 1, e.Delay}
	}
	keep := len(want) > 0
	for _, v := range vms {
		if _, listed := want[v.Name]; !listed && v.AutostartOrder > 0 {
			keep = true
		}
	}
	if err := s.applyAutostart(r.Context(), node, cli, exe, want, keep); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// applyAutostart writes each VM's {order, delay} into its vm.json, takes
// Docker's own restart policy off it (the helper starts it instead), then
// creates the helper, or removes it when no VM on the node has an order
// (keep false).
func (s *Server) applyAutostart(ctx context.Context, node vm.Node, cli *client.Client, exe string, settings map[string][2]int, keep bool) error {
	for name, set := range settings {
		if err := vm.SaveAutostart(ctx, cli, node, name, set[0], set[1]); err != nil {
			return err
		}
		if err := docker.SetAutostart(ctx, cli, name, false); err != nil {
			return fmt.Errorf("changing the restart policy of %s: %w", name, err)
		}
	}
	var err error
	switch {
	case !keep:
		err = docker.RemoveAutostart(ctx, cli)
	case node.IsLocal():
		err = docker.EnsureAutostart(ctx, cli, exe, s.version)
	default:
		err = docker.EnsureRemoteAutostart(ctx, cli, node.SSHHost, node.Password, exe)
	}
	if err != nil {
		return fmt.Errorf("saved, but the autostart helper on %s: %w", node.Name, err)
	}
	return nil
}

// autostartBinary returns the dockerhv binary the node's autostart helper
// runs: this app's own locally, the installed GODockerHV's on a remote host.
// ordered is false for a remote host without GODockerHV.
func (s *Server) autostartBinary(ctx context.Context, node vm.Node) (exe string, ordered bool, err error) {
	if node.IsLocal() {
		exe, err = os.Executable()
		if err != nil {
			return "", false, fmt.Errorf("locating this app's binary: %w", err)
		}
		return exe, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	exe, ordered = vm.DiscoverBinary(ctx, node.SSHHost, node.Password)
	return exe, ordered, nil
}

// nodeVMs lists the node's VMs with their vm.json settings.
func (s *Server) nodeVMs(ctx context.Context, node vm.Node, cli *client.Client) ([]docker.VM, error) {
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return nil, err
	}
	if !node.IsLocal() {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := docker.ApplyRemoteDetails(ctx, node.SSHHost, node.Password, vms); err != nil {
			return nil, fmt.Errorf("reading the VMs' settings on %s: %w", node.Name, err)
		}
	}
	return vms, nil
}
