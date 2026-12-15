package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// The table shows each VM's last scheduled backup; the helper's status is
// read at most this often per host, not on every poll.
const backupStatusTTL = 30 * time.Second

type cachedBackupStatus struct {
	at time.Time
	st docker.BackupStatus
	ok bool
}

func (s *Server) cachedBackupStatus(ctx context.Context, node string, cli *client.Client) (docker.BackupStatus, bool) {
	s.backupStatusMu.Lock()
	c, hit := s.backupStatus[node]
	s.backupStatusMu.Unlock()
	if hit && time.Since(c.at) < backupStatusTTL {
		return c.st, c.ok
	}
	st, ok, err := docker.ReadBackupStatus(ctx, cli)
	if err != nil {
		log.Printf("reading the backup status of %s: %v", node, err)
	}
	s.backupStatusMu.Lock()
	s.backupStatus[node] = cachedBackupStatus{at: time.Now(), st: st, ok: ok}
	s.backupStatusMu.Unlock()
	return st, ok
}

func (s *Server) forgetBackupStatus(node string) {
	s.backupStatusMu.Lock()
	delete(s.backupStatus, node)
	s.backupStatusMu.Unlock()
}

// applyLastBackups puts each VM's last scheduled backup on the table rows.
func (s *Server) applyLastBackups(ctx context.Context, node string, cli *client.Client, vms []docker.VM) {
	st, ok := s.cachedBackupStatus(ctx, node, cli)
	if !ok {
		return
	}
	for i := range vms {
		if run, found := st.VMs[vms[i].Name]; found {
			vms[i].LastBackup = &run
		}
	}
}

// backupSchedInfo is the scheduled-backup part of the Backups dialog.
type backupSchedInfo struct {
	Schedule *vm.BackupSchedule     `json:"schedule"`
	Settings *docker.BackupSettings `json:"settings,omitempty"` // left out on polls
	Last     *docker.BackupRun      `json:"last,omitempty"`
	Next     time.Time              `json:"next"`
	Current  string                 `json:"current,omitempty"` // the VM the helper is backing up
	Helper   string                 `json:"helper"`            // "running" | "stopped" | "none"
}

func (s *Server) backupSchedInfo(ctx context.Context, node vm.Node, cli *client.Client, name string, withSettings bool) backupSchedInfo {
	info := backupSchedInfo{Schedule: node.BackupSchedule, Helper: "none"}
	if withSettings {
		b := docker.BackupSettings{Keep: docker.DefaultBackupKeep}
		if req, err := vm.LoadMeta(ctx, cli, node, name); err == nil && req.Backup != nil {
			b = *req.Backup
			b.Keep = b.KeepOrDefault()
		}
		info.Settings = &b
	}
	exists, running, err := docker.BackupHelperRunning(ctx, cli)
	switch {
	case err != nil || !exists:
	case running:
		info.Helper = "running"
	default:
		info.Helper = "stopped"
	}
	if exists {
		if st, ok, err := docker.ReadBackupStatus(ctx, cli); err == nil && ok {
			if run, found := st.VMs[name]; found {
				info.Last = &run
			}
			info.Next = st.Next
			if st.Current != nil {
				info.Current = st.Current.VM
			}
		}
	}
	return info
}

// handleSetBackupSchedule sets when a host's backup helper runs, and
// creates the helper (or removes it when the schedule is turned off). It
// runs on the host itself, so a remote host needs GODockerHV installed.
func (s *Server) handleSetBackupSchedule(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Node string `json:"node"`
		Off  bool   `json:"off"`
		Time string `json:"time"`
		Days []int  `json:"days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	var sched *vm.BackupSchedule
	if !body.Off {
		sched = &vm.BackupSchedule{Time: body.Time, Days: body.Days}
		slices.Sort(sched.Days)
		if err := vm.ValidateBackupSchedule(*sched); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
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
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	node = s.backupNode(r.Context(), node)
	if sched != nil && node.BackupDir == "" {
		http.Error(w, "set a backup folder for "+node.Name+" first", http.StatusConflict)
		return
	}
	defer s.forgetBackupStatus(node.Name)

	if node.IsLocal() {
		exe, err := os.Executable()
		if err != nil {
			http.Error(w, "locating this app's binary: "+err.Error(), http.StatusInternalServerError)
			return
		}
		configPath, err := filepath.Abs(s.configPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := vm.SetBackupSchedule(s.configPath, s.vmsDir, node.Name, sched); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if sched == nil {
			err = docker.RemoveBackupHelper(r.Context(), cli)
		} else {
			err = docker.EnsureBackupHelper(r.Context(), cli, exe, s.version, configPath)
		}
		if err != nil {
			http.Error(w, "saved, but the backup helper: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	inst, ok := vm.DiscoverInstall(ctx, node.SSHHost, node.Password)
	if !ok {
		http.Error(w, "scheduled backups on "+node.Name+" need GODockerHV installed there (the schedule runs on that host)", http.StatusConflict)
		return
	}
	version, _ := vm.DiscoverVersion(ctx, node.SSHHost, node.Password)
	if !vm.VersionAtLeast(version, vm.RemoteBackupScheduleSince) {
		http.Error(w, fmt.Sprintf("%s runs GODockerHV %s: update it to %s or later for scheduled backups", node.Name, version, vm.RemoteBackupScheduleSince), http.StatusConflict)
		return
	}
	if err := vm.SetRemoteBackupSchedule(ctx, node.SSHHost, node.Password, inst, sched); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := vm.SetBackupSchedule(s.configPath, s.vmsDir, node.Name, sched); err != nil {
		log.Printf("keeping the backup schedule of %s: %v", node.Name, err)
	}
	if sched == nil {
		err = docker.RemoveBackupHelper(ctx, cli)
	} else {
		err = docker.EnsureRemoteBackupHelper(ctx, cli, node.SSHHost, node.Password, filepath.Join(inst.Dir, "dockerhv"), filepath.Join(inst.Dir, "config.json"))
	}
	if err != nil {
		http.Error(w, "saved, but the backup helper on "+node.Name+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetBackupSettings is a VM's own part of the schedule, kept in its
// vm.json: included or not, whether it may be shut down, how many to keep.
func (s *Server) handleSetBackupSettings(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body docker.BackupSettings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateBackupSettings(body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, cli, err := s.resolveVMNode(r.Context(), name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := vm.SaveBackupSettings(r.Context(), cli, node, name, body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
