package web

import (
	"encoding/json"
	"net/http"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// requireStoppedForSnapshot mirrors the bash app's require_stopped_for_snapshot():
// qemu-img needs exclusive access to the qcow2 file, which a running VM's
// QEMU process holds open.
func (s *Server) requireStoppedForSnapshot(w http.ResponseWriter, r *http.Request, name string) (cli *client.Client, diskDir string, ok bool) {
	_, cli, err := s.resolveVMNode(r.Context(), name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return nil, "", false
	}
	if err := s.vmBusy(r.Context(), cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return nil, "", false
	}
	vmInfo, err := docker.GetVM(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, "", false
	}
	if vmInfo.Status == "running" {
		http.Error(w, name+" must be stopped before managing snapshots (the disk file needs to be free)", http.StatusConflict)
		return nil, "", false
	}
	diskDir, err = docker.DiskDir(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, "", false
	}
	return cli, diskDir, true
}

func (s *Server) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	_, cli, err := s.resolveVMNode(r.Context(), name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	diskDir, err := docker.DiskDir(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	snaps, err := docker.ListSnapshots(r.Context(), cli, name, diskDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(snaps)
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		http.Error(w, "snapshot name is required", http.StatusBadRequest)
		return
	}
	// qemu-img snapshot -l prints tags in whitespace-separated columns, so a
	// name with a space would come back truncated and be unrestorable.
	if err := vm.ValidateName(body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cli, diskDir, ok := s.requireStoppedForSnapshot(w, r, name)
	if !ok {
		return
	}
	existing, err := docker.ListSnapshots(r.Context(), cli, name, diskDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, e := range existing {
		if e == body.Name {
			http.Error(w, "a snapshot named '"+body.Name+"' already exists", http.StatusConflict)
			return
		}
	}
	if err := docker.CreateSnapshot(r.Context(), cli, name, diskDir, body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRestoreSnapshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	snap := r.PathValue("snap")
	cli, diskDir, ok := s.requireStoppedForSnapshot(w, r, name)
	if !ok {
		return
	}
	if err := docker.RestoreSnapshot(r.Context(), cli, name, diskDir, snap); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	snap := r.PathValue("snap")
	cli, diskDir, ok := s.requireStoppedForSnapshot(w, r, name)
	if !ok {
		return
	}
	if err := docker.DeleteSnapshot(r.Context(), cli, name, diskDir, snap); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
