package web

import (
	"encoding/json"
	"net/http"

	"dockerhv/internal/vm"
)

// handleListOrphans powers the dashboard's "recoverable VMs" bar: DisksRoot
// folders (checked on every configured node) with a saved vm.json but no
// matching container, e.g. left behind by Clean's `docker container prune`
// (which only removes the container record, never the disk). A node that's
// currently unreachable is skipped rather than failing the whole request —
// its orphans (if any) just won't show up until it's reachable again.
func (s *Server) handleListOrphans(w http.ResponseWriter, r *http.Request) {
	orphans := []vm.Orphan{}
	for _, n := range vm.LoadNodes(s.configPath, s.vmsDir) {
		if n.DisksRoot == "" {
			continue
		}
		cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
		if err != nil {
			continue
		}
		found, err := vm.ListOrphans(r.Context(), cli, n)
		if err != nil {
			continue
		}
		orphans = append(orphans, found...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(orphans)
}

// handleRecreateVM rebuilds the container from a VM's saved vm.json —
// same disk, same ports, same resources — without touching its existing
// disk image (Create's mkdir/qemu-img-create steps are already guarded by
// "if not exists"). Unlike every other per-VM handler, this can't resolve
// its node via resolveVMNode (an orphan has no container to find, that's
// the whole premise) — the caller must say which node, sourced from
// handleListOrphans' response.
func (s *Server) handleRecreateVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var body struct {
		Node      string `json:"node"`
		LaunchNow bool   `json:"launch_now"`
	}
	json.NewDecoder(r.Body).Decode(&body) // no body is fine — Node/LaunchNow just stay zero-valued (local, false)

	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if err := s.vmBusy(r.Context(), node, cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	why, err := s.nameInUse(r.Context(), node, cli, name, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if why != "" {
		http.Error(w, why, http.StatusConflict)
		return
	}

	req, err := vm.LoadMeta(r.Context(), cli, node, name)
	if err != nil {
		http.Error(w, "no saved vm.json for "+name+" on "+node.Name+": "+err.Error(), http.StatusNotFound)
		return
	}
	// Trust the URL/folder name over whatever's embedded in the JSON — the
	// folder is what NameTaken above and vm.ListOrphans keyed this recover
	// on, so a stale or hand-edited "name" field inside vm.json must never
	// steer Create() to build a container/vmDir/diskDir under a different
	// name than the one just checked and shown to the user.
	req.Name = name
	req.Node = node.Name

	networks, err := s.nodeNetworks(r.Context(), node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if status, err := s.createVM(r.Context(), node, cli, networks, req, false); err != nil {
		http.Error(w, err.Error(), status)
		return
	}

	if req.Network == vm.LocalIPNetworkName {
		if err := s.ensureNetdOn(r.Context(), cli, node, ""); err != nil {
			http.Error(w, "recreated, but the helper on "+node.Name+" did not start: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if body.LaunchNow {
		if status, err := s.startVM(r.Context(), node, cli, name); err != nil {
			http.Error(w, "recreated but not started: "+err.Error(), status)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"name": name})
}
