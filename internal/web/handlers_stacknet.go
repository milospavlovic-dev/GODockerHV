package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/render"
	"dockerhv/internal/vm"
)

// handleStackNetworks lists a stack's networks (any stack on the host, not
// only ours), for the VM's Stacks dialog.
func (s *Server) handleStackNetworks(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateStackName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	nets, err := docker.StackNetworks(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(nets)
}

// handleSetVMStacks puts a VM on stack networks (or takes it off) and sets
// the guest ports stacks reach. The container joins and leaves at once,
// running or not; the ports and the short DNS names come with the VM's
// next start.
func (s *Server) handleSetVMStacks(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body struct {
		Links []docker.StackLink `json:"links"`
		Ports []int              `json:"ports"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateStackLinks(body.Links); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	ctx := r.Context()
	if err := s.vmBusy(ctx, node, cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	before, err := vm.LoadMeta(ctx, cli, node, name)
	if err != nil {
		http.Error(w, "no saved config for "+name+": "+err.Error(), http.StatusNotFound)
		return
	}
	// A new link must name a network of that stack; one already saved may
	// point at a stack that is down now.
	for _, l := range body.Links {
		if slices.Contains(before.StackLinks, l) {
			continue
		}
		nets, err := docker.StackNetworks(ctx, cli, l.Stack)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !slices.Contains(nets, l.Network) {
			http.Error(w, fmt.Sprintf("%s is not a network of stack %s (is the stack deployed?)", l.Network, l.Stack), http.StatusBadRequest)
			return
		}
	}
	if err := vm.SaveStackLinks(ctx, cli, node, name, body.Links, body.Ports); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp := struct {
		Missing []string `json:"missing,omitempty"`
		Notes   []string `json:"notes,omitempty"`
	}{}
	missing, err := docker.SyncStackNetworks(ctx, cli, name, body.Links)
	if err != nil {
		http.Error(w, "saved, but "+err.Error(), http.StatusInternalServerError)
		return
	}
	resp.Missing = missing
	if info.State != nil && info.State.Running {
		if vm.StackNetConf(before.StackLinks, before.StackPorts) != vm.StackNetConf(body.Links, body.Ports) {
			resp.Notes = append(resp.Notes, "Ports open to stacks and short names (db instead of db.<network>) change at the VM's next start.")
		}
	}
	if info.Config != nil && info.Config.Labels[docker.LabelTemplate] != render.TemplateHash(before.OSType) && (len(body.Ports) > 0 || len(body.Links) > 0) {
		resp.Notes = append(resp.Notes, "This VM's start.sh is from an older version: until Modify → Save, stacks reach it only on 22 and 3389, and it uses only the long names (db.<network>).")
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// vmsOnStack lists a host's VMs linked to a stack, with their links.
func (s *Server) vmsOnStack(ctx context.Context, node vm.Node, cli *client.Client, stack string) []docker.VM {
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return nil
	}
	if !node.IsLocal() {
		docker.ApplyRemoteDetails(ctx, node.SSHHost, node.Password, vms)
	}
	var out []docker.VM
	for _, v := range vms {
		if slices.ContainsFunc(v.StackLinks, func(l docker.StackLink) bool { return l.Stack == stack }) {
			out = append(out, v)
		}
	}
	return out
}

// joinStackVMs puts the VMs linked to a stack on its networks, after
// compose made them (again). Returns lines for the action's log.
func (s *Server) joinStackVMs(ctx context.Context, node vm.Node, cli *client.Client, stack string) string {
	var lines []string
	for _, v := range s.vmsOnStack(ctx, node, cli, stack) {
		if _, err := docker.SyncStackNetworks(ctx, cli, v.Name, v.StackLinks); err != nil {
			lines = append(lines, "VM "+v.Name+": "+err.Error())
			continue
		}
		lines = append(lines, "VM "+v.Name+" is on the stack's network")
	}
	return strings.Join(lines, "\n")
}

// rejoinStackVMs is joinStackVMs after a failed down, which may have failed
// because ctx ran out.
func (s *Server) rejoinStackVMs(ctx context.Context, node vm.Node, cli *client.Client, stack string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	return s.joinStackVMs(ctx, node, cli, stack)
}

// forgetStackLinks drops a deleted stack from its VMs' saved links. A VM
// in the middle of a backup or restore keeps its link (a restore would
// write vm.json back anyway); it only points at a stack that is gone.
func (s *Server) forgetStackLinks(ctx context.Context, node vm.Node, cli *client.Client, stack string) string {
	var lines []string
	for _, v := range s.vmsOnStack(ctx, node, cli, stack) {
		if err := s.vmBusy(ctx, node, cli, v.Name); err != nil {
			lines = append(lines, "VM "+v.Name+" keeps its link to "+stack+": "+err.Error())
			continue
		}
		links := slices.DeleteFunc(slices.Clone(v.StackLinks), func(l docker.StackLink) bool { return l.Stack == stack })
		if err := vm.SaveStackLinks(ctx, cli, node, v.Name, links, v.StackPorts); err != nil {
			lines = append(lines, "VM "+v.Name+": "+err.Error())
		}
	}
	return strings.Join(lines, "\n")
}

// leaveStackVMs takes the VMs linked to a stack off its networks, so
// compose can remove them.
func (s *Server) leaveStackVMs(ctx context.Context, node vm.Node, cli *client.Client, stack string) string {
	var lines []string
	for _, v := range s.vmsOnStack(ctx, node, cli, stack) {
		if err := docker.LeaveStack(ctx, cli, v.Name, stack); err != nil {
			lines = append(lines, "VM "+v.Name+": "+err.Error())
			continue
		}
		lines = append(lines, "VM "+v.Name+" left the stack's network")
	}
	return strings.Join(lines, "\n")
}
