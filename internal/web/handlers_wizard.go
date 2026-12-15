package web

import (
	"encoding/json"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"

	dockeractions "dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg := vm.LoadConfig(s.configPath)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cfg)
}

// handleSaveConfig validates both folders exist (creating them if the
// caller opted in via ?create=true, mirroring ensure_dir_exists()'s
// create-on-confirm behavior) before persisting. Always the LOCAL
// machine's config — a remote node's disks_root/iso_repo are configured
// once via the Hosts dialog (POST /api/nodes) instead, since they live on
// that node's own filesystem, not this one's.
func (s *Server) handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	var cfg vm.Config
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if cfg.DisksRoot == "" || cfg.ISORepo == "" {
		http.Error(w, "both disks_root and iso_repo are required", http.StatusBadRequest)
		return
	}

	create := r.URL.Query().Get("create") == "true"
	for _, dir := range []string{cfg.DisksRoot, cfg.ISORepo} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			if !create {
				http.Error(w, dir+" does not exist", http.StatusConflict)
				return
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}

	// The wizard only sends the two folders; the backup folder and schedule
	// are set in the Backups dialog and must survive this save.
	var current vm.Config
	if data, err := os.ReadFile(s.configPath); err == nil {
		json.Unmarshal(data, &current)
	}
	cfg.BackupDir, cfg.BackupOnRoot, cfg.BackupSameAsDisks = current.BackupDir, current.BackupOnRoot, current.BackupSameAsDisks
	cfg.BackupSchedule = current.BackupSchedule
	if err := vm.SaveConfig(s.configPath, cfg); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cfg)
}

// handleListISOs lists files directly under the given node's ISO repo (?
// node=, default the local machine) — the web equivalent of the bash
// wizard's `yad --file` picker, since a browser can't browse the server's
// filesystem directly, generalized in Phase 3 to any configured node's own
// repo (reached over SSH via internal/docker/remotefs.go for a non-local
// one).
func (s *Server) handleListISOs(w http.ResponseWriter, r *http.Request) {
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if node.ISORepo == "" {
		http.Error(w, "ISO repo not configured for "+node.Name, http.StatusConflict)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	files, err := vm.ListISOs(r.Context(), cli, node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(files)
}

// handleBrowse lets the wizard's/Hosts dialog's location pickers navigate a
// filesystem graphically instead of the user typing a path blind — a
// browser can't show a native picker for a server's folders, so this
// returns one directory level at a time (current path, parent, and
// subdirectories) for the frontend to render as a breadcrumb + clickable
// list. ?node= (default the local machine) picks which node's filesystem:
// for a remote one this goes through docker.RemoteReadSubdirs (a
// throwaway container bind-mounting the requested path itself and listing
// its immediate subdirectories) — the only way to browse a machine this
// process has no direct filesystem access to.
func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	path := r.URL.Query().Get("path")
	if node.IsLocal() {
		if path == "" {
			if home, err := os.UserHomeDir(); err == nil {
				path = home
			} else {
				path = "/"
			}
		}
		path = filepath.Clean(path)

		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			http.Error(w, "not a directory: "+path, http.StatusBadRequest)
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		dirs := []string{}
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				dirs = append(dirs, e.Name())
			}
		}
		sort.Strings(dirs)
		writeBrowseResult(w, path, dirs)
		return
	}

	// Remote node: no "home directory" to default to without an extra
	// round trip, so start at "/" — the user navigates down from there.
	if path == "" {
		path = "/"
	}
	path = pathpkg.Clean(path)

	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	names, err := dockeractions.RemoteReadSubdirs(r.Context(), cli, path, "")
	if err != nil {
		http.Error(w, "not a directory on "+node.Name+": "+path, http.StatusBadRequest)
		return
	}
	dirs := []string{}
	for _, n := range names {
		if !strings.HasPrefix(n, ".") {
			dirs = append(dirs, n)
		}
	}
	sort.Strings(dirs)
	writeBrowseResult(w, path, dirs)
}

func writeBrowseResult(w http.ResponseWriter, path string, dirs []string) {
	result := struct {
		Path   string   `json:"path"`
		Parent string   `json:"parent,omitempty"`
		Dirs   []string `json:"dirs"`
	}{Path: path, Dirs: dirs}
	if parent := pathpkg.Dir(filepath.ToSlash(path)); parent != filepath.ToSlash(path) {
		result.Parent = parent
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// handleCheckName checks name availability on the given node (?node=,
// default the local machine) — Docker container names are only unique per
// daemon, not across every configured node, so this is scoped to one node,
// matching how vm.NameTaken/vm.Create themselves are node-scoped.
func (s *Server) handleCheckName(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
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
	why := ""
	if err := vm.ValidateName(name); err != nil {
		why = err.Error()
	} else if why, err = s.nameInUse(r.Context(), node, cli, name, true); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"available": why == "", "reason": why})
}

// handleSuggestPorts mirrors the wizard's default port fields: same base
// ports as the bash app (noVNC 8007, RDP 3390, SSH 2223), computed live
// against the given node (?node=, default the local machine) — port
// availability is per-daemon, so suggestions must come from whichever
// node the VM will actually run on — plus the native VNC port (5900, base
// 5901) published alongside noVNC.
func (s *Server) handleSuggestPorts(w http.ResponseWriter, r *http.Request) {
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
	vnc, err := vm.SuggestPort(r.Context(), cli, 8006, 8007)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	vncRaw, err := vm.SuggestPort(r.Context(), cli, 5900, 5901)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rdp, err := vm.SuggestPort(r.Context(), cli, 3389, 3390)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	ssh, err := vm.SuggestPort(r.Context(), cli, 22, 2223)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]uint16{"vnc": vnc, "vnc_raw": vncRaw, "rdp": rdp, "ssh": ssh})
}

func (s *Server) handleCreateVM(w http.ResponseWriter, r *http.Request) {
	var body struct {
		vm.CreateRequest
		LaunchNow bool `json:"launch_now"`
		// First boot of a cloud-image VM only; never saved.
		CloudPassword string `json:"cloud_password"`
		CloudDNS      string `json:"cloud_dns"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}

	if body.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateCreateRequest(body.CreateRequest); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if node.DisksRoot == "" || node.ISORepo == "" {
		http.Error(w, "disks_root/iso_repo not configured for "+node.Name, http.StatusConflict)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	why, err := s.nameInUse(r.Context(), node, cli, body.Name, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if why != "" {
		http.Error(w, why, http.StatusConflict)
		return
	}

	body.CreateRequest.Node = node.Name
	var remoteExe string
	if body.Network == vm.LocalIPNetworkName {
		if body.CloudImage == "" {
			http.Error(w, "a VM installed from ISO gets '"+vm.LocalIPNetworkName+"' from its Network dialog", http.StatusBadRequest)
			return
		}
		uplink, exe, status, err := s.prepareLocalIP(r.Context(), node, cli, body.Name, body.LocalIPs)
		if err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		remoteExe = exe
		prefix, _ := uplink.Subnet.Mask.Size()
		body.CloudInit = &vm.CloudInit{LocalIPPrefix: prefix}
	}
	if body.CloudImage != "" {
		if body.CloudInit == nil {
			body.CloudInit = &vm.CloudInit{}
		}
		if body.CloudSSHKey == "" && body.CloudPassword == "" {
			http.Error(w, "give an SSH key, a password, or both", http.StatusBadRequest)
			return
		}
		if body.CloudPassword != "" {
			if len(body.CloudPassword) < 8 {
				http.Error(w, "the password must have at least 8 characters", http.StatusBadRequest)
				return
			}
			hash, err := vm.HashGuestPassword(body.CloudPassword)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			body.CloudInit.PasswordHash = hash
		}
		body.CloudInit.DNS = strings.TrimSpace(body.CloudDNS)
	}
	networks, err := s.nodeNetworks(r.Context(), node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name, err := vm.Create(r.Context(), cli, node, networks, body.CreateRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if body.Network == vm.LocalIPNetworkName {
		if err := s.ensureNetdOn(r.Context(), cli, node, remoteExe); err != nil {
			http.Error(w, "VM created, but the helper on "+node.Name+" did not start: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}

	if body.LaunchNow {
		if err := s.refuseDuplicate(r.Context(), node, cli, name); err != nil {
			http.Error(w, "created but not started: "+err.Error(), http.StatusConflict)
			return
		}
		if err := dockeractions.StartVM(r.Context(), cli, name); err != nil {
			http.Error(w, "created but failed to start: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"name": name})
}
