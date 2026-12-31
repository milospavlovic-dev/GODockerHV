package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// sanitizeNodesForResponse returns a copy of nodes with Password cleared —
// GET /api/nodes must never send a stored password back to the browser,
// even though it round-trips through nodes.json via the same Node struct.
func sanitizeNodesForResponse(nodes []vm.Node) []vm.Node {
	out := make([]vm.Node, len(nodes))
	for i, n := range nodes {
		n.Password = ""
		out[i] = n
	}
	return out
}

// handleListNodes returns every configured node, the local machine
// (vm.LocalNodeName) always first — mirrors handleListNetworks.
func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sanitizeNodesForResponse(nodes))
}

// handleCreateNode adds a new remote host, reachable over SSH — mirrors
// handleCreateNetwork's validate/reject-duplicate/save shape, but also
// actually dials the node before saving it: a host entry that can't be
// reached is worse than useless, since every future VM assigned to it
// would fail opaquely instead of failing clearly right here.
//
// disks_root/iso_repo/vms_dir are deliberately OPTIONAL here — the user
// can't be expected to already know a fresh remote server's directory
// layout before ever connecting to it. Add the host with just its
// connection info, confirm it's reachable, then fill in the paths
// afterward via handleUpdateNode (the Hosts dialog's "Browse…" buttons use
// handleBrowse's ?node= support to navigate the now-reachable filesystem
// instead of the user typing paths blind).
func (s *Server) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		SSHHost   string `json:"ssh_host"`
		Password  string `json:"password"`
		DisksRoot string `json:"disks_root"`
		ISORepo   string `json:"iso_repo"`
		VMsDir    string `json:"vms_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" || body.SSHHost == "" {
		http.Error(w, "name and ssh_host are required", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateName(body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := vm.ValidateSSHHost(body.SSHHost); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.EqualFold(body.Name, vm.LocalNodeName) {
		http.Error(w, "'"+body.Name+"' is reserved for the local machine", http.StatusBadRequest)
		return
	}

	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	for _, n := range nodes {
		if strings.EqualFold(n.Name, body.Name) {
			http.Error(w, "a host named '"+body.Name+"' already exists", http.StatusBadRequest)
			return
		}
	}

	node := vm.Node{
		Name: body.Name, SSHHost: body.SSHHost, Password: body.Password,
		DisksRoot: body.DisksRoot, ISORepo: body.ISORepo, VMsDir: body.VMsDir,
	}
	if _, err := s.clients.Get(node.Name, node.SSHHost, node.Password); err != nil {
		http.Error(w, fmt.Sprintf("could not reach %s: %v", body.SSHHost, err), http.StatusBadRequest)
		return
	}
	if node.DisksRoot == "" && node.ISORepo == "" && node.VMsDir == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		if inst, ok := vm.DiscoverInstall(ctx, node.SSHHost, node.Password); ok {
			node.DisksRoot, node.ISORepo, node.VMsDir = inst.DisksRoot, inst.ISORepo, inst.VMsDir
			node.BackupDir, node.BackupOnRoot, node.BackupSameAsDisks = inst.BackupDir, inst.BackupOnRoot, inst.BackupSameAsDisks
			node.StacksDir = inst.StacksDir
		}
		cancel()
	}

	err := vm.UpdateNodes(s.configPath, func(stored []vm.Node) ([]vm.Node, error) {
		for _, n := range stored {
			if strings.EqualFold(n.Name, node.Name) {
				return nil, fmt.Errorf("a host named '%s' already exists", node.Name)
			}
		}
		return append(stored, node), nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUpdateNode changes an existing (non-builtin) node's connection
// info and/or disks_root/iso_repo/vms_dir — the follow-up step after
// handleCreateNode, once the user has browsed the now-reachable remote
// filesystem (via handleBrowse's ?node= support) and knows what to put
// there. Any field left as "" in the body keeps its current stored value,
// except password: an explicit empty string clears it (switching back to
// key-based auth), since there'd be no other way to remove a stored one.
func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	idx := -1
	for i, n := range nodes {
		if n.Name == name {
			idx = i
			break
		}
	}
	if idx == -1 {
		http.Error(w, "host '"+name+"' not found", http.StatusNotFound)
		return
	}
	if nodes[idx].Builtin {
		http.Error(w, "the local machine is configured via Locations, not here", http.StatusBadRequest)
		return
	}

	var body struct {
		SSHHost   string  `json:"ssh_host"`
		Password  *string `json:"password"` // pointer: nil = leave unchanged, "" = clear
		DisksRoot string  `json:"disks_root"`
		ISORepo   string  `json:"iso_repo"`
		VMsDir    string  `json:"vms_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}

	if body.SSHHost != "" {
		if err := vm.ValidateSSHHost(body.SSHHost); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	change := func(n *vm.Node) {
		if body.SSHHost != "" {
			n.SSHHost = body.SSHHost
		}
		if body.Password != nil {
			n.Password = *body.Password
		}
		if body.DisksRoot != "" {
			n.DisksRoot = body.DisksRoot
		}
		if body.ISORepo != "" {
			n.ISORepo = body.ISORepo
		}
		if body.VMsDir != "" {
			n.VMsDir = body.VMsDir
		}
	}
	updated := nodes[idx]
	change(&updated)

	if body.SSHHost != "" || body.Password != nil {
		s.clients.Forget(name) // connection info changed — the cached client (if any) is stale
		if _, err := s.clients.Get(updated.Name, updated.SSHHost, updated.Password); err != nil {
			http.Error(w, fmt.Sprintf("could not reach %s: %v", updated.SSHHost, err), http.StatusBadRequest)
			return
		}
	}

	if err := vm.UpdateNode(s.configPath, name, change); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sanitizeNodesForResponse([]vm.Node{updated})[0])
}

// handleDeleteNode removes a remote host entry. Refusing to touch VMs
// already assigned to it is deferred until a VM can actually be assigned
// to a non-local node (see the multi-host-storage plan's Phase 3) — there's
// nothing to check yet in this phase.
func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	var target *vm.Node
	for i := range nodes {
		if nodes[i].Name == name {
			target = &nodes[i]
			break
		}
	}
	if target == nil {
		http.Error(w, "host '"+name+"' not found", http.StatusNotFound)
		return
	}
	if target.Builtin {
		http.Error(w, "the local machine cannot be removed", http.StatusBadRequest)
		return
	}

	err := vm.UpdateNodes(s.configPath, func(stored []vm.Node) ([]vm.Node, error) {
		return slices.DeleteFunc(stored, func(n vm.Node) bool { return n.Name == name }), nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.clients.Forget(name)
	if target.Password != "" {
		if err := docker.ForgetHostKey(target.SSHHost); err != nil {
			log.Printf("forgetting the SSH host key of %s: %v", target.SSHHost, err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTestNode re-dials (or reuses a cached, already-healthy connection
// to) a configured node and reports whether it's reachable — the "Test
// connection" button in the Hosts dialog.
func (s *Server) handleTestNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	var target *vm.Node
	for i := range nodes {
		if nodes[i].Name == name {
			target = &nodes[i]
			break
		}
	}
	if target == nil {
		http.Error(w, "host '"+name+"' not found", http.StatusNotFound)
		return
	}

	s.clients.Forget(name) // force a fresh dial rather than trusting a stale cached connection
	if _, err := s.clients.Get(target.Name, target.SSHHost, target.Password); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
