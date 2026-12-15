package web

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// handleListContainers lists every host's containers that are not VMs,
// grouped into stacks; an unreachable host is skipped, as in handleListVMs.
func (s *Server) handleListContainers(w http.ResponseWriter, r *http.Request) {
	all := []docker.Stack{}
	for _, n := range vm.LoadNodes(s.configPath, s.vmsDir) {
		cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
		if err != nil {
			continue
		}
		stacks, err := docker.ListContainers(r.Context(), cli)
		if err != nil {
			continue
		}
		if n.StacksDir != "" {
			if folders, err := stackHost(n).StackFolders(r.Context(), n.StacksDir); err == nil {
				stacks = docker.MarkOwnStacks(stacks, n.StacksDir, folders)
			}
		}
		for i := range stacks {
			if stacks[i].Ours && len(stacks[i].Containers) > 0 {
				stacks[i].HasRollback = docker.HasRollback(r.Context(), cli, stacks[i].Name)
			}
			stacks[i].Node = n.Name
		}
		all = append(all, stacks...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(all)
}

// containerClient resolves ?node= to its Docker client, writing the error
// response itself when it fails. Container names are unique only per host,
// so unlike the VM routes the host comes from the request.
func (s *Server) containerClient(w http.ResponseWriter, r *http.Request) (*client.Client, bool) {
	n, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil, false
	}
	cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return nil, false
	}
	return cli, true
}

func (s *Server) handleContainerLog(w http.ResponseWriter, r *http.Request) {
	cli, ok := s.containerClient(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	info, err := docker.GetContainer(r.Context(), cli, name)
	if err != nil {
		containerError(w, err)
		return
	}
	tty := info.Config != nil && info.Config.Tty
	out, err := docker.ContainerLog(r.Context(), cli, info.ID, vmLogLines, tty)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, out)
}

func (s *Server) containerActionHandler(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cli, ok := s.containerClient(w, r)
		if !ok {
			return
		}
		info, err := docker.GetContainer(r.Context(), cli, r.PathValue("name"))
		if err != nil {
			containerError(w, err)
			return
		}
		if err := docker.ContainerAction(r.Context(), cli, info.ID, action); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) stackActionHandler(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cli, ok := s.containerClient(w, r)
		if !ok {
			return
		}
		names, err := docker.StackContainers(r.Context(), cli, r.PathValue("name"))
		if err != nil {
			containerError(w, err)
			return
		}
		if err := docker.StackAction(r.Context(), cli, names, action); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// containerError: 404 for a container or stack that isn't there, 400 for
// one the container actions refuse (a VM or our helper), 500 otherwise.
func containerError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errdefs.IsNotFound(err):
		status = http.StatusNotFound
	case errdefs.IsInvalidParameter(err):
		status = http.StatusBadRequest
	}
	http.Error(w, err.Error(), status)
}
