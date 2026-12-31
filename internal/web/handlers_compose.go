package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

func stackHost(n vm.Node) docker.Host {
	return docker.Host{SSHHost: n.SSHHost, Password: n.Password}
}

// stacksNode returns node with the Stacks folder the host itself uses: for
// a remote host running GODockerHV, the one in its own config.json.
// nodes.json keeps a copy for the dashboard's polling.
func (s *Server) stacksNode(ctx context.Context, node vm.Node) vm.Node {
	if node.IsLocal() {
		return node
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	inst, ok := vm.DiscoverInstall(ctx, node.SSHHost, node.Password)
	if !ok || inst.StacksDir == node.StacksDir {
		return node
	}
	node.StacksDir = inst.StacksDir
	vm.SetStacksFolder(s.configPath, s.vmsDir, node.Name, node.StacksDir)
	return node
}

// handleGetStacksFolder reports a host's Stacks folder, a suggestion when
// none is set (beside the VM disks), and its docker compose version ("" if
// the plugin is missing).
func (s *Server) handleGetStacksFolder(w http.ResponseWriter, r *http.Request) {
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node = s.stacksNode(r.Context(), node)
	suggested := ""
	if node.DisksRoot != "" {
		suggested = path.Join(path.Dir(path.Clean(node.DisksRoot)), "DockerStacks")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"folder":    node.StacksDir,
		"suggested": suggested,
		"compose":   stackHost(node).ComposeVersion(ctx),
	})
}

// handleSetStacksFolder creates the folder if needed (as the app's user,
// so its stacks belong to that user), checks it can be written, and saves
// it: on a remote host running GODockerHV in that host's own config.json
// too.
func (s *Server) handleSetStacksFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Node   string `json:"node"`
		Folder string `json:"folder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateStacksDir(body.Folder); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := stackHost(node).PrepareStacksFolder(ctx, body.Folder); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !node.IsLocal() {
		if inst, ok := vm.DiscoverInstall(ctx, node.SSHHost, node.Password); ok {
			version, _ := vm.DiscoverVersion(ctx, node.SSHHost, node.Password)
			if !vm.VersionAtLeast(version, vm.RemoteStacksFolderSince) {
				http.Error(w, fmt.Sprintf("%s runs GODockerHV %s: update it to %s or later to set its Stacks folder from here (or set it in that host's own dashboard)", node.Name, version, vm.RemoteStacksFolderSince), http.StatusConflict)
				return
			}
			if err := vm.SetRemoteStacksFolder(ctx, node.SSHHost, node.Password, inst, body.Folder); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	if err := vm.SetStacksFolder(s.configPath, s.vmsDir, node.Name, body.Folder); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ownStack resolves ?node= and the {name} of one of the host's own stacks
// (a folder with a compose file in its Stacks folder), writing the error
// response itself when that fails.
func (s *Server) ownStack(w http.ResponseWriter, r *http.Request) (vm.Node, *client.Client, string, bool) {
	name := r.PathValue("name")
	if err := vm.ValidateStackName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return vm.Node{}, nil, "", false
	}
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return vm.Node{}, nil, "", false
	}
	if node.StacksDir == "" {
		http.Error(w, "no Stacks folder is set for "+node.Name, http.StatusConflict)
		return vm.Node{}, nil, "", false
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return vm.Node{}, nil, "", false
	}
	folders, err := stackHost(node).StackFolders(r.Context(), node.StacksDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return vm.Node{}, nil, "", false
	}
	if !slices.Contains(folders, name) {
		http.Error(w, fmt.Sprintf("stack %s not found in %s", name, node.StacksDir), http.StatusNotFound)
		return vm.Node{}, nil, "", false
	}
	return node, cli, name, true
}

// writeLog answers a compose action with its output; a failure keeps the
// output and adds the error, as an image build does.
func writeLog(w http.ResponseWriter, out string, err error) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, docker.JoinLog(out, "", "ERROR: "+err.Error()))
		return
	}
	if strings.TrimSpace(out) == "" {
		out = "Done.\n"
	}
	io.WriteString(w, out)
}

func (s *Server) handleGetStackFile(w http.ResponseWriter, r *http.Request) {
	node, _, name, ok := s.ownStack(w, r)
	if !ok {
		return
	}
	file, content, hash, err := stackHost(node).ReadStackFile(r.Context(), node.StacksDir, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"file": file, "content": content, "hash": hash})
}

// handleCreateStack makes a new stack folder with its compose file; Deploy
// is a separate request.
func (s *Server) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Node    string `json:"node"`
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*docker.MaxComposeFile)).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateStackName(body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if node.StacksDir == "" {
		http.Error(w, "no Stacks folder is set for "+node.Name, http.StatusConflict)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if err := stackHost(node).CheckProject(r.Context(), cli, node.StacksDir, body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := stackHost(node).WriteStackFile(r.Context(), node.StacksDir, body.Name, body.Content, "", true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSaveStackFile replaces a stack's compose file if nobody changed it
// on disk since the editor loaded it (409 otherwise).
func (s *Server) handleSaveStackFile(w http.ResponseWriter, r *http.Request) {
	node, _, name, ok := s.ownStack(w, r)
	if !ok {
		return
	}
	var body struct {
		Content string `json:"content"`
		Hash    string `json:"hash"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*docker.MaxComposeFile)).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := stackHost(node).WriteStackFile(r.Context(), node.StacksDir, name, body.Content, body.Hash, false); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, docker.ErrChangedOnDisk) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// composeArgs are the plain compose actions: same command, nothing else.
var composeArgs = map[string][]string{
	"start":   {"start"},
	"stop":    {"stop"},
	"restart": {"restart"},
	"deploy":  {"up", "-d"},
	"down":    {"down"},
}

// composeTimeout ends an action whose host went away: it holds the stack.
const composeTimeout = time.Hour

// claimStack lets one action at a time change a stack.
func (s *Server) claimStack(w http.ResponseWriter, node vm.Node, name string) (done func(), ok bool) {
	key := jobKey(node, name)
	if _, taken := s.stackActions.LoadOrStore(key, true); taken {
		http.Error(w, "another action on "+name+" is still running", http.StatusConflict)
		return nil, false
	}
	return func() { s.stackActions.Delete(key) }, true
}

func (s *Server) composeActionHandler(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		node, cli, name, ok := s.ownStack(w, r)
		if !ok {
			return
		}
		done, ok := s.claimStack(w, node, name)
		if !ok {
			return
		}
		defer done()
		if err := stackHost(node).CheckProject(r.Context(), cli, node.StacksDir, name); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		host := stackHost(node)
		// A closed tab must not cut an Update in half.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), composeTimeout)
		defer cancel()
		switch action {
		case "update":
			out, err := host.Compose(ctx, node.StacksDir, name, "pull")
			if err != nil {
				writeLog(w, out, err)
				return
			}
			images, err := host.ComposeImages(ctx, node.StacksDir, name)
			if err != nil {
				writeLog(w, out, err)
				return
			}
			kept, err := docker.KeepForRollback(ctx, cli, name, images)
			out = docker.JoinLog("Kept for Rollback:", strings.Join(kept, "\n"), "", out)
			if err != nil {
				writeLog(w, out, err)
				return
			}
			up, err := host.Compose(ctx, node.StacksDir, name, "up", "-d")
			writeLog(w, docker.JoinLog(out, up, s.joinStackVMs(ctx, node, cli, name)), err)
		case "rollback":
			restored, err := docker.RestoreRollback(ctx, cli, name)
			if err != nil {
				writeLog(w, "", err)
				return
			}
			up, err := host.Compose(ctx, node.StacksDir, name, "up", "-d")
			writeLog(w, docker.JoinLog("Back to:", strings.Join(restored, "\n"), "", up, s.joinStackVMs(ctx, node, cli, name)), err)
		case "down":
			left := s.leaveStackVMs(ctx, node, cli, name)
			out, err := host.Compose(ctx, node.StacksDir, name, composeArgs[action]...)
			if err != nil { // the stack may still run
				out = docker.JoinLog(out, s.rejoinStackVMs(ctx, node, cli, name))
			}
			writeLog(w, docker.JoinLog(left, out), err)
		default:
			out, err := host.Compose(ctx, node.StacksDir, name, composeArgs[action]...)
			if err == nil && action != "stop" {
				out = docker.JoinLog(out, s.joinStackVMs(ctx, node, cli, name))
			}
			writeLog(w, out, err)
		}
	}
}

// handleDeleteStack takes the stack down and removes its folder with all
// its data.
func (s *Server) handleDeleteStack(w http.ResponseWriter, r *http.Request) {
	node, cli, name, ok := s.ownStack(w, r)
	if !ok {
		return
	}
	done, ok := s.claimStack(w, node, name)
	if !ok {
		return
	}
	defer done()
	if err := stackHost(node).CheckProject(r.Context(), cli, node.StacksDir, name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	// A closed tab must not leave the folder half deleted, or the VMs off
	// the network of a stack that still runs.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), composeTimeout)
	defer cancel()
	// The VMs' saved links go only once the stack is really gone: a failed
	// down or folder delete leaves a stack they must still rejoin.
	left := s.leaveStackVMs(ctx, node, cli, name)
	out, err := stackHost(node).Compose(ctx, node.StacksDir, name, "down", "--remove-orphans")
	out = docker.JoinLog(left, out)
	if err != nil { // the stack may still run
		writeLog(w, docker.JoinLog(out, s.rejoinStackVMs(ctx, node, cli, name)), err)
		return
	}
	if err := docker.DeleteStackFolder(ctx, cli, node.StacksDir, name); err != nil {
		writeLog(w, out, err)
		return
	}
	docker.DropRollback(ctx, cli, name)
	out = docker.JoinLog(out, s.forgetStackLinks(ctx, node, cli, name))
	writeLog(w, docker.JoinLog(out, "Deleted "+path.Join(node.StacksDir, name)), nil)
}

// handleSearchImages searches Docker Hub through the chosen host's Docker.
func (s *Server) handleSearchImages(w http.ResponseWriter, r *http.Request) {
	term := strings.TrimSpace(r.URL.Query().Get("q"))
	if term == "" || len(term) > 100 {
		http.Error(w, "type what to search for (up to 100 characters)", http.StatusBadRequest)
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
	hits, err := docker.SearchImages(r.Context(), cli, term)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(hits)
}

func (s *Server) handleImageTags(w http.ResponseWriter, r *http.Request) {
	repo := r.URL.Query().Get("repo")
	if err := docker.ValidateHubRepo(repo); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	tags, err := docker.HubTags(r.Context(), repo)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tags)
}
