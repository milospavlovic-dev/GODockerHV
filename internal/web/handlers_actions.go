package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/qmp"
	"dockerhv/internal/vm"
)

func (s *Server) handleStartVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if status, err := s.startVM(r.Context(), node, cli, name); err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// startVM is Start with every check Start makes; the status goes with err.
func (s *Server) startVM(ctx context.Context, node vm.Node, cli *client.Client, name string) (int, error) {
	if err := s.vmBusy(ctx, node, cli, name); err != nil {
		return http.StatusConflict, err
	}
	if err := s.refuseDuplicate(ctx, node, cli, name); err != nil {
		return http.StatusConflict, err
	}
	err := s.joinAndStart(ctx, node, cli, name)
	if errors.Is(err, docker.ErrNetworkGone) {
		if status, rerr := s.remakeForNetwork(ctx, node, cli, name); rerr != nil {
			return status, fmt.Errorf("%w; making them again failed: %w", err, rerr)
		}
		err = s.joinAndStart(ctx, node, cli, name)
	}
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if node.IsLocal() {
		// Observe-only (see qmp.WatchLog), and only for the local node: the
		// QMP socket is a plain unix socket on that node's own filesystem,
		// dialable directly only when it's the same machine this process
		// runs on. Just logs events,
		// doesn't act on any of them. Runs until the VM's qemu process exits
		// and the socket closes, so this goroutine cleans itself up without
		// needing to be tracked anywhere.
		go qmp.WatchLog(context.Background(), name, filepath.Join(s.vmsDir, name, "qmp.sock"), log.Printf)
	}
	return 0, nil
}

// joinAndStart joins the stack networks in vm.json, made again by a compose
// up from a terminal while the VM was off, and starts the VM; a stack that
// is down does not keep it from starting.
func (s *Server) joinAndStart(ctx context.Context, node vm.Node, cli *client.Client, name string) error {
	if req, err := vm.LoadMeta(ctx, cli, node, name); err == nil {
		if _, err := docker.SyncStackNetworks(ctx, cli, name, req.StackLinks); err != nil {
			return err
		}
	}
	return docker.StartVM(ctx, cli, name)
}

// remakeForNetwork makes a VM's container again from its vm.json, and with
// it the deleted network it was on (docker.ErrNetworkGone), so the VM keeps
// its MAC address.
func (s *Server) remakeForNetwork(ctx context.Context, node vm.Node, cli *client.Client, name string) (int, error) {
	unlock, err := s.holdVM(ctx, node, cli, name, "change")
	if err != nil {
		return http.StatusConflict, err
	}
	defer unlock()
	req, err := vm.LoadMeta(ctx, cli, node, name)
	if err != nil {
		return http.StatusNotFound, fmt.Errorf("no saved config for %s: %w", name, err)
	}
	req.Name = name
	return s.recreateStoppedVM(ctx, cli, node, req)
}

func (s *Server) handleStopVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	_, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	stop := docker.StopVM
	if r.URL.Query().Get("force") == "true" {
		stop = docker.ForceStopVM
	}
	if err := stop(r.Context(), cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleGetVMConfig returns a VM's saved vm.json — the Modify dialog uses
// this to prefill its cores/threads/RAM/extra-disk fields with the VM's
// current spec before the user edits them.
func (s *Server) handleGetVMConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	req, err := vm.LoadMeta(r.Context(), cli, node, name)
	if err != nil {
		http.Error(w, "no saved config for "+name+": "+err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(req)
}

// handleGetVNCPassword returns a VM's VNC/noVNC password, generated once by
// vm.Create (see ensureVNCPassword) and stored as a bare file next to its
// disk images — never part of vm.json, so it never round-trips through
// handleGetVMConfig. A VM created before this password existed needs one
// Modify+Save (or any other recreate) to get both the password file and a
// start.sh that actually enforces it.
func (s *Server) handleGetVNCPassword(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	pw, err := vm.ReadVNCPassword(r.Context(), cli, node, name)
	if err != nil {
		http.Error(w, "no VNC password yet for "+name+" — Modify and Save once to generate one", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"password": pw})
}

const vmLogLines = 500

func (s *Server) handleVMLog(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	out, err := docker.VMLog(r.Context(), cli, name, vmLogLines)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, out)
}

// handleModifyVM edits an existing VM's cores/threads/RAM/extra disks/ISOs
// by merging the changed fields onto its saved vm.json, then removing and
// recreating the container — same "if not exists" disk semantics as
// handleRecreateVM, so growing RAM/cores, adding a disk, or swapping in a
// new ISO (e.g. VirtIO drivers forgotten during install, or an Office ISO
// for an already-installed VM) never touches the existing boot disk. A
// running VM is refused (see recreateStoppedVM). Stays on whatever node the
// VM is already on — Modify doesn't move a VM between nodes.
func (s *Server) handleModifyVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var body struct {
		Cores          int      `json:"cores"`
		Threads        int      `json:"threads"`
		RAMGB          int      `json:"ram_gb"`
		ExtraDiskSizes []string `json:"extra_disk_sizes"`
		ExtraDiskIndex []int    `json:"extra_disk_index"` // which disk each size is, 0 = a new one (vm.ChangeExtraDisks)
		ISOFiles       []string `json:"iso_files"`        // nil (key absent) leaves the VM's ISOs untouched
		OSType         string   `json:"os_type"`          // "" keeps it; only Linux <-> Windows (same disk layout, the template differs)
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateResources(body.Cores, body.Threads, body.RAMGB); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, size := range body.ExtraDiskSizes {
		if err := vm.ValidateDiskSize(size); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	for _, f := range body.ISOFiles {
		if err := vm.ValidateISOFilename(f); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	// Input validated before any of this — resolving a VM's node means
	// asking each configured node's Docker daemon in turn, which for a
	// remote node is a real network round trip (see resolveVMNode), so
	// malformed input should never get that far.
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	unlock, err := s.holdVM(r.Context(), node, cli, name, "change")
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer unlock()

	req, err := vm.LoadMeta(r.Context(), cli, node, name)
	if err != nil {
		http.Error(w, "no saved config for "+name+": "+err.Error(), http.StatusNotFound)
		return
	}
	req.Name = name
	req.Cores = body.Cores
	req.Threads = body.Threads
	req.RAMGB = body.RAMGB
	if err := vm.ChangeExtraDisks(r.Context(), cli, node, &req, body.ExtraDiskSizes, body.ExtraDiskIndex); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.ISOFiles != nil {
		req.ISOFiles = body.ISOFiles
	}
	if body.OSType != "" && body.OSType != req.OSType {
		switchable := map[string]bool{"Linux": true, "Windows": true}
		if !switchable[body.OSType] || !switchable[req.OSType] {
			http.Error(w, fmt.Sprintf("can't change %s from %s to %s: only Linux and Windows can be swapped", name, req.OSType, body.OSType), http.StatusBadRequest)
			return
		}
		req.OSType = body.OSType
	}

	if status, err := s.recreateStoppedVM(r.Context(), cli, node, req); err != nil {
		http.Error(w, err.Error(), status)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"name": name})
}

// stoppedStates are the container states RemoveVM can force-remove without
// killing a live guest — anything else (running, paused, restarting) still
// has a qemu process inside.
var stoppedStates = map[string]bool{"created": true, "exited": true, "dead": true}

// recreateStoppedVM swaps a VM's container for one built from req, for
// Modify and network changes. The old container is kept aside until the new
// one is made, and comes back if that fails; a browser that disconnects
// doesn't stop the swap half-way. Docker's restart policy lives on the
// container alone (an autostart order is in vm.json), so it has to be
// carried across by hand. The caller holds the VM's lock. Returns the HTTP
// status to report alongside a non-nil error.
func (s *Server) recreateStoppedVM(ctx context.Context, cli *client.Client, node vm.Node, req vm.CreateRequest) (int, error) {
	current, err := docker.GetVM(ctx, cli, req.Name)
	if err != nil {
		return http.StatusNotFound, err
	}
	if !stoppedStates[current.Status] {
		return http.StatusConflict, fmt.Errorf("stop %s before changing it (it is %s)", req.Name, current.Status)
	}
	if err := vm.ValidateCreateRequest(req); err != nil {
		return http.StatusBadRequest, err
	}

	networks, err := s.nodeNetworks(ctx, node)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if err := vm.CheckNetworkKnown(networks, req.Network, node.Name); err != nil {
		return http.StatusBadRequest, err
	}
	ctx = context.WithoutCancel(ctx)
	// An ordered VM is started by the autostart helper, not Docker.
	if err := vm.Replace(ctx, cli, node, networks, req, current.Autostart && req.AutostartOrder == 0); err != nil {
		return http.StatusInternalServerError, err
	}
	return 0, nil
}

// handleDeleteVM always removes the container and this project's own
// vms/<name>/ bookkeeping folder (start.sh etc. — regenerated from scratch
// by vm.Create, so it's safe to wipe unconditionally and lets the name be
// reused right away). If ?deleteFiles=true is set, it also wipes the VM's
// disk directory — mirroring the bash dashboard's two-step "remove
// container, then optionally wipe files" confirmation flow, which the
// frontend is responsible for prompting before calling this endpoint.
// Never touches the old DockerHV project's files.
func (s *Server) handleDeleteVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	deleteFiles := r.URL.Query().Get("deleteFiles") == "true"

	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := s.vmBusy(r.Context(), node, cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	// Once the container is gone, only this still knows the folder; a closed
	// tab must not leave it half deleted.
	ctx := context.WithoutCancel(r.Context())
	diskDir, err := docker.DiskDir(ctx, cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := docker.RemoveVM(ctx, cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := vm.RemoveVMFiles(ctx, cli, node, name, diskDir, deleteFiles); err != nil {
		http.Error(w, "the VM is deleted, but not all of its files: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
