package web

import (
	"encoding/json"
	"net/http"

	"dockerhv/internal/docker"
)

// handleImageStatus reports the managed hypervisor image's status on a
// node (?node=, default the local machine) — every node has its own
// Docker image cache, so this (like handleBuildImage/handleCleanStatus/
// handleClean) needs its own client per node rather than always s.cli.
func (s *Server) handleImageStatus(w http.ResponseWriter, r *http.Request) {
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
	status, err := docker.GetImageStatus(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

// handleBuildImage blocks until the build finishes and returns the full log
// as plain text — same "wait for it, then show the log" shape as the bash
// app's build_image() piping into a yad --text-info window. s.templatesDir
// is always read locally (the machine dockerhv's own process runs on) and
// streamed to the target node's Docker API as a build context — the node
// itself never needs local access to the Dockerfile.
func (s *Server) handleBuildImage(w http.ResponseWriter, r *http.Request) {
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
	log, err := docker.BuildImage(r.Context(), cli, s.templatesDir)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(log + "\n\nERROR: " + err.Error()))
		return
	}
	w.Write([]byte(log))
}
