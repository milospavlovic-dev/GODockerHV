package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// cloudDownload is one image being fetched on one host.
type cloudDownload struct {
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Running bool   `json:"running"`
	Error   string `json:"error,omitempty"`
}

type cloudDownloads struct {
	mu sync.Mutex
	m  map[string]*cloudDownload
}

func cloudKey(node, image string) string { return node + "\x00" + image }

func (c *cloudDownloads) get(key string) *cloudDownload {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d := c.m[key]; d != nil {
		c := *d
		return &c
	}
	return nil
}

// begin registers a download unless one for key already runs.
func (c *cloudDownloads) begin(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*cloudDownload{}
	}
	if d := c.m[key]; d != nil && d.Running {
		return false
	}
	c.m[key] = &cloudDownload{Running: true}
	return true
}

func (c *cloudDownloads) update(key string, f func(*cloudDownload)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d := c.m[key]; d != nil {
		f(d)
	}
}

// handleCloudImages lists the cloud images and, for one host, which are
// downloaded and which are downloading.
func (s *Server) handleCloudImages(w http.ResponseWriter, r *http.Request) {
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if node.DisksRoot == "" {
		http.Error(w, "the disks folder is not set for "+node.Name, http.StatusConflict)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	files, err := docker.CloudImageFiles(r.Context(), cli, node.DisksRoot)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	have := map[string]bool{}
	for _, f := range files {
		have[f] = true
	}
	type entry struct {
		vm.CloudImage
		Downloaded bool           `json:"downloaded"`
		Download   *cloudDownload `json:"download,omitempty"`
	}
	var out []entry
	for _, img := range vm.CloudImages() {
		out = append(out, entry{CloudImage: img, Downloaded: have[img.File], Download: s.cloud.get(cloudKey(node.Name, img.Key))})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// handleDownloadCloudImage starts fetching an image on a host (or fetches
// a newer one over it); the list shows the progress.
func (s *Server) handleDownloadCloudImage(w http.ResponseWriter, r *http.Request) {
	img, err := vm.LookupCloudImage(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if node.DisksRoot == "" {
		http.Error(w, "the disks folder is not set for "+node.Name, http.StatusConflict)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	key := cloudKey(node.Name, img.Key)
	if !s.cloud.begin(key) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	finished := s.working()
	go func() {
		defer finished()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		err := docker.DownloadCloudImage(ctx, cli, node.DisksRoot, img.URL, img.SumsURL, img.Algo, img.File, func(done, total int64) {
			s.cloud.update(key, func(d *cloudDownload) { d.Done, d.Total = done, total })
		})
		s.cloud.update(key, func(d *cloudDownload) {
			d.Running = false
			if err != nil {
				d.Error = err.Error()
			}
		})
	}()
	w.WriteHeader(http.StatusAccepted)
}

// handleSSHKeys offers the public keys of the user this app runs as, so a
// new cloud VM can take one with a click.
func (s *Server) handleSSHKeys(w http.ResponseWriter, r *http.Request) {
	type key struct {
		File string `json:"file"`
		Key  string `json:"key"`
	}
	keys := []key{}
	if home, err := os.UserHomeDir(); err == nil {
		paths, _ := filepath.Glob(filepath.Join(home, ".ssh", "*.pub"))
		sort.Strings(paths)
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil || len(data) > 16<<10 {
				continue
			}
			line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
			if vm.ValidateSSHKey(line) == nil {
				keys = append(keys, key{File: filepath.Base(p), Key: line})
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(keys)
}
