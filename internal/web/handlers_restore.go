package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"slices"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/host"
	"dockerhv/internal/vm"
)

// restoreOriginal is a VM that has the name of a backup's VM, on any host
// that answers: the original a restore elsewhere would run next to.
type restoreOriginal struct {
	Node      string `json:"node"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Autostart bool   `json:"autostart"`
}

// vmsNamed finds the VMs with one of names on the hosts that answer.
func (s *Server) vmsNamed(ctx context.Context, names []string) ([]restoreOriginal, []string) {
	var found []restoreOriginal
	var unreachable []string
	for _, n := range vm.LoadNodes(s.configPath, s.vmsDir) {
		cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
		if err != nil {
			unreachable = append(unreachable, n.Name)
			continue
		}
		nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		vms, err := docker.ListVMs(nctx, cli)
		cancel()
		if err != nil {
			unreachable = append(unreachable, n.Name)
			continue
		}
		for _, v := range vms {
			if slices.Contains(names, v.Name) {
				found = append(found, restoreOriginal{Node: n.Name, Name: v.Name, Status: v.Status, Autostart: v.Autostart || v.AutostartOrder > 0})
			}
		}
	}
	return found, unreachable
}

// handleListRestore is the host's "Restore from backup" dialog: the
// backups in a folder on that host (by default its backup folder, which
// other hosts sharing it write to as well), and where VMs with those names
// exist now.
func (s *Server) handleListRestore(w http.ResponseWriter, r *http.Request) {
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	node = s.backupNode(r.Context(), node)
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		dir = node.BackupDir
	}
	resp := struct {
		Node         string            `json:"node"`
		Folder       string            `json:"folder"`
		BackupFolder string            `json:"backup_folder"`
		Host         string            `json:"host,omitempty"`
		Backups      []vm.BackupEntry  `json:"backups"`
		Existing     []restoreOriginal `json:"existing"`
		Unreachable  []string          `json:"unreachable"`
		NoImage      bool              `json:"no_image"`
		Error        string            `json:"error,omitempty"`
	}{Node: node.Name, Folder: dir, BackupFolder: node.BackupDir, Backups: []vm.BackupEntry{}, Existing: []restoreOriginal{}, Unreachable: []string{}}
	if st, err := docker.GetImageStatus(r.Context(), cli); err == nil {
		resp.NoImage = !st.Exists
	}
	if dir == "" {
		resp.Error = "this host has no backup folder: choose the folder to restore from"
	} else if entries, own, err := vm.FindBackups(r.Context(), cli, node, dir); err != nil {
		resp.Error = err.Error()
	} else {
		resp.Backups, resp.Host = entries, own
		var names []string
		for _, e := range entries {
			if !slices.Contains(names, e.VM) {
				names = append(names, e.VM)
			}
		}
		found, unreachable := s.vmsNamed(r.Context(), names)
		resp.Existing = append(resp.Existing, found...)
		resp.Unreachable = append(resp.Unreachable, unreachable...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleDeleteFoundBackup deletes a backup the Restore dialog lists, also
// one whose VM no longer exists (the VM's own Backups list needs the VM).
func (s *Server) handleDeleteFoundBackup(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rel, base := q.Get("path"), q.Get("backup")
	for _, check := range []error{vm.ValidateBackupPath(rel), vm.ValidateBackupName(base)} {
		if check != nil {
			http.Error(w, check.Error(), http.StatusBadRequest)
			return
		}
	}
	if s.beingRestored(base) {
		http.Error(w, base+" is being restored now", http.StatusConflict)
		return
	}
	node, err := s.resolveNode(q.Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	node = s.backupNode(r.Context(), node)
	if err := vm.DeleteBackupAt(r.Context(), cli, node, q.Get("dir"), rel, base); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, vm.ErrBackupNotFound) {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// beingRestored says whether a restore reads the backup now, on any host:
// they may share the folder. Its name has the VM and the time in it.
func (s *Server) beingRestored(backup string) bool {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	for _, j := range s.jobs {
		if j.Running && j.backup == backup {
			return true
		}
	}
	return false
}

// handleRestoreAs restores a backup from a folder on this host (its backup
// folder, which other hosts may share, or any other) as a new VM on it: the way to move a VM to another
// host or bring back one whose host died. The name may change (it must be
// free on every host that answers); MAC, IP addresses and UUID never do,
// so the duplicate check keeps it from running next to its original. What
// this host lacks is left out and reported: a network, ISO files, free
// host ports. The original is never deleted; on request it is shut down
// and its autostart turned off, once the restore has worked.
func (s *Server) handleRestoreAs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Node         string `json:"node"`
		Dir          string `json:"dir"`  // "" is the host's backup folder
		Path         string `json:"path"` // where the backup lies below Dir
		Backup       string `json:"backup"`
		As           string `json:"as"`
		StopOriginal bool   `json:"stop_original"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	for _, check := range []error{vm.ValidateName(body.As), vm.ValidateBackupPath(body.Path), vm.ValidateBackupName(body.Backup)} {
		if check != nil {
			http.Error(w, check.Error(), http.StatusBadRequest)
			return
		}
	}
	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	node = s.backupNode(r.Context(), node)
	if st, err := docker.GetImageStatus(r.Context(), cli); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	} else if !st.Exists {
		http.Error(w, node.Name+" has no debian13-hypervisor image yet: build it first (Create in the host bar)", http.StatusConflict)
		return
	}
	if body.Dir == "" {
		body.Dir = node.BackupDir
	}
	all, _, err := vm.FindBackups(r.Context(), cli, node, body.Dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	i := slices.IndexFunc(all, func(e vm.BackupEntry) bool { return e.Dir == body.Path && e.Name == body.Backup })
	if i < 0 {
		http.Error(w, "backup "+body.Backup+" not found in "+body.Dir, http.StatusNotFound)
		return
	}
	src := all[i]
	existing, _ := s.vmsNamed(r.Context(), []string{src.VM, body.As})
	var originals []restoreOriginal
	for _, e := range existing {
		if e.Name == body.As {
			http.Error(w, fmt.Sprintf("a VM named %s already exists on %s: choose another name", body.As, e.Node), http.StatusConflict)
			return
		}
		originals = append(originals, e)
	}
	if err := s.vmBusy(r.Context(), node, cli, body.As); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err := s.startJob(r.Context(), node, cli, body.As, "restore", "Restoring"); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.setJobBackup(node, body.As, body.Backup)
	detail := fmt.Sprintf("backup %s of %s from %s", body.Backup, src.VM, path.Join(body.Dir, body.Path))
	if body.As != src.VM {
		detail += " as " + body.As
	}
	s.runJob(node, body.As, jobAuditEntry(r, "Restore to host", body.As, detail), func(ctx context.Context) error {
		var notes []string
		var netdExe string
		req, err := vm.RestoreAs(ctx, cli, node, body.Dir, body.Path, body.Backup, body.As, func(req *vm.CreateRequest) error {
			var err error
			netdExe, err = s.fitRestoredVM(ctx, node, cli, req, &notes)
			return err
		})
		if err != nil {
			return err
		}
		s.setJobStep(node, body.As, "Creating the VM")
		networks, err := s.nodeNetworks(ctx, node)
		if err != nil {
			return err
		}
		if _, err := vm.Create(ctx, cli, node, networks, req); err != nil {
			return fmt.Errorf("the files of %s are restored, but creating its container failed (Recover can retry): %w", body.As, err)
		}
		if req.Network == vm.LocalIPNetworkName {
			if err := s.ensureNetdOn(ctx, cli, node, netdExe); err != nil {
				notes = append(notes, "the Local IP helper on "+node.Name+" did not start: "+err.Error())
			}
		}
		if body.StopOriginal {
			s.setJobStep(node, body.As, "Shutting down the original")
			for _, o := range originals {
				if err := s.retireOriginal(ctx, o); err != nil {
					notes = append(notes, err.Error())
				} else {
					notes = append(notes, fmt.Sprintf("%s on %s is shut down and no longer starts with its host", o.Name, o.Node))
				}
			}
		}
		s.setJobNotes(node, body.As, notes)
		return nil
	})
	w.WriteHeader(http.StatusAccepted)
}

// fitRestoredVM adapts a restored vm.json to the host it now lives on.
// Identity stays: a network this host lacks is left out, with the MAC and
// IP addresses kept for when one is chosen again. It returns the binary
// the host's Local IP helper runs, when the VM keeps that network.
func (s *Server) fitRestoredVM(ctx context.Context, node vm.Node, cli *client.Client, req *vm.CreateRequest, notes *[]string) (string, error) {
	if len(req.ISOFiles) > 0 {
		have, err := vm.ListISOs(ctx, cli, node)
		if err != nil {
			return "", fmt.Errorf("listing the ISO files of %s: %w", node.Name, err)
		}
		var kept []string
		for _, f := range req.ISOFiles {
			if slices.Contains(have, f) {
				kept = append(kept, f)
			} else {
				*notes = append(*notes, fmt.Sprintf("ISO %s is not in the ISO folder of %s and was detached", f, node.Name))
			}
		}
		req.ISOFiles = kept
	}

	exe, why := s.networkOnNode(ctx, node, req)
	if why != "" {
		*notes = append(*notes, fmt.Sprintf("network %q is left out: %s. Its MAC and IP addresses are kept; choose a network before starting it", req.Network, why))
		req.Network = ""
	}

	changed, err := vm.ReassignTakenPorts(ctx, cli, node, req)
	if err != nil {
		return "", err
	}
	*notes = append(*notes, changed...)
	return exe, nil
}

// networkOnNode says why req's network can't be used on node ("" when it
// can), and for Local IP the binary its helper runs on node.
func (s *Server) networkOnNode(ctx context.Context, node vm.Node, req *vm.CreateRequest) (exe, why string) {
	if req.Network == "" || req.Network == "Docker" {
		return "", ""
	}
	networks, err := s.nodeNetworks(ctx, node)
	if err != nil {
		return "", err.Error()
	}
	if !slices.ContainsFunc(networks, func(n vm.Network) bool { return n.Name == req.Network }) {
		return "", "neither this app nor that host's GODockerHV knows it"
	}
	switch req.Network {
	case vm.LANNetworkName:
		if !node.IsLocal() {
			return "", "only that host's own GODockerHV can set it"
		}
	case vm.LocalIPNetworkName:
		if !node.IsLocal() {
			dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			found, ok := vm.DiscoverBinary(dctx, node.SSHHost, node.Password)
			cancel()
			if !ok {
				return "", node.Name + " does not run GODockerHV, whose helper it needs"
			}
			exe = found
		}
		if len(req.LocalIPs) == 0 {
			return "", "it has no IP address"
		}
		ifaces, err := nodeIfaces(ctx, node)
		if err != nil {
			return "", err.Error()
		}
		if _, err := host.FindUplink(net.ParseIP(req.LocalIPs[0].IP), net.ParseIP(req.LocalIPs[0].Gateway), ifaces); err != nil {
			return "", fmt.Sprintf("%s is not in a network of %s", req.LocalIPs[0].IP, node.Name)
		}
	}
	return exe, ""
}

// retireOriginal shuts the original down and turns its autostart off. It
// is never deleted.
func (s *Server) retireOriginal(ctx context.Context, o restoreOriginal) error {
	node, err := s.resolveNode(o.Node)
	if err != nil {
		return err
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		return fmt.Errorf("%s on %s was not shut down: %w", o.Name, o.Node, err)
	}
	var errs []error
	// Read again: the restore took a while.
	if now, err := docker.GetVM(ctx, cli, o.Name); err != nil {
		errs = append(errs, fmt.Errorf("checking whether it runs: %w", err))
	} else if !stoppedStates[now.Status] {
		if err := docker.StopVM(ctx, cli, o.Name); err != nil {
			errs = append(errs, fmt.Errorf("shutting it down: %w", err))
		}
	}
	if err := s.setAutostart(ctx, node, cli, o.Name, false); err != nil {
		errs = append(errs, fmt.Errorf("turning its autostart off: %w", err))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s on %s: %w", o.Name, o.Node, err)
	}
	return nil
}

// handleRestoreJob is the restore dialog's progress: the job runs under
// the new VM's name.
func (s *Server) handleRestoreJob(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(s.job(node, name))
}
