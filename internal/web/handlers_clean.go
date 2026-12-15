package web

import (
	"encoding/json"
	"net/http"

	"dockerhv/internal/docker"
)

// handleCleanStatus and handleClean act on a node (?node=, default the
// local machine) — every node has its own Docker containers/images/build
// cache to report on and prune.
func (s *Server) handleCleanStatus(w http.ResponseWriter, r *http.Request) {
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
	status, err := docker.GetCleanStatus(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

func (s *Server) handleClean(w http.ResponseWriter, r *http.Request) {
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
	// What could not be removed is in result.Errors, next to what was:
	// a partial clean is still reported as one.
	result, err := docker.Clean(r.Context(), cli, r.URL.Query().Get("unused") == "true")
	if err != nil && len(result.Errors) == 0 {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
