package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/auth"
	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// vmJob is a backup or restore running in the background: both take
// minutes, far longer than a request should.
type vmJob struct {
	Kind    string    `json:"kind"` // "backup" | "restore"
	Step    string    `json:"step"`
	Running bool      `json:"running"`
	Error   string    `json:"error,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Notes   []string  `json:"notes,omitempty"` // what a finished job changed or left out

	backup string // the backup a restore reads
	unlock func()
}

// jobKey is a VM's key in jobs: two hosts can have a VM of the same name.
func jobKey(node vm.Node, name string) string {
	return node.Name + "/" + name
}

// startJob claims name for a job, refusing while another one runs on it:
// one of this app's (jobs) or anyone's on the host (the Docker-level lock,
// which runJob releases).
func (s *Server) startJob(ctx context.Context, node vm.Node, cli *client.Client, name, kind, step string) error {
	if j := s.job(node, name); j != nil && j.Running {
		return fmt.Errorf("a %s of %s is already running", j.Kind, name)
	}
	unlock, err := docker.LockVM(ctx, cli, name, kind, "app")
	if err != nil {
		return err
	}
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	s.jobs[jobKey(node, name)] = &vmJob{Kind: kind, Step: step, Running: true, Started: time.Now(), unlock: unlock}
	return nil
}

func (s *Server) setJobBackup(node vm.Node, name, backup string) {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	if j := s.jobs[jobKey(node, name)]; j != nil {
		j.backup = backup
	}
}

func (s *Server) setJobStep(node vm.Node, name, step string) {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	if j := s.jobs[jobKey(node, name)]; j != nil {
		j.Step = step
	}
}

func (s *Server) setJobNotes(node vm.Node, name string, notes []string) {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	if j := s.jobs[jobKey(node, name)]; j != nil {
		j.Notes = notes
	}
}

func (s *Server) endJob(node vm.Node, name string, err error) {
	s.jobsMu.Lock()
	j := s.jobs[jobKey(node, name)]
	s.jobsMu.Unlock()
	if j == nil {
		return
	}
	// Outside jobsMu: it may wait for a remote host.
	j.unlock()
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	j.Running, j.Ended, j.Step = false, time.Now(), ""
	if err != nil {
		j.Error = err.Error()
	}
}

func (s *Server) job(node vm.Node, name string) *vmJob {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	if j := s.jobs[jobKey(node, name)]; j != nil {
		c := *j
		return &c
	}
	return nil
}

// vmBusy refuses anything that would touch a VM's disk or container while
// a backup or restore of it runs (a started VM would write to the disk
// being archived).
func (s *Server) vmBusy(ctx context.Context, node vm.Node, cli *client.Client, name string) error {
	if j := s.job(node, name); j != nil && j.Running {
		return fmt.Errorf("%s is busy: a %s is running", name, j.Kind)
	}
	held, ok, err := docker.VMLocked(ctx, cli, name)
	if err != nil {
		return err
	}
	if ok {
		return held.Error(name)
	}
	return nil
}

// holdVM takes a VM for a change made within one request, so no backup, start
// or other change of it begins meanwhile. The lock is released even when
// the browser is gone.
func (s *Server) holdVM(ctx context.Context, node vm.Node, cli *client.Client, name, kind string) (unlock func(), err error) {
	if j := s.job(node, name); j != nil && j.Running {
		return nil, fmt.Errorf("%s is busy: a %s is running", name, j.Kind)
	}
	return docker.LockVM(ctx, cli, name, kind, "app")
}

// runJob runs fn in the background. While it runs the desktop app stays
// up even if its tab is closed, so a VM stopped for a backup is started
// again. A failure is audited separately, since the request that started
// the job was already recorded as accepted.
func (s *Server) runJob(node vm.Node, name string, entry auth.AuditEntry, fn func(ctx context.Context) error) {
	done := s.working()
	go func() {
		defer done()
		ctx := context.Background()
		err := fn(ctx)
		s.endJob(node, name, err)
		if err != nil {
			log.Printf("%s %s: %v", entry.Action, name, err)
			if s.auth != nil {
				entry.Time, entry.Error = time.Now(), err.Error()
				s.recordAudit(entry)
			}
		}
	}()
}

func jobAuditEntry(r *http.Request, action, name, detail string) auth.AuditEntry {
	user, _ := r.Context().Value(userKey).(string)
	return auth.AuditEntry{User: user, IP: clientIP(r), Action: action + " (finished)", Target: name, Detail: detail}
}

// backupNode returns node with the backup folder the host itself uses:
// for a remote host running GODockerHV, the one in its own config.json,
// which its own app and its scheduled backups read. nodes.json keeps a
// copy for requests that don't ask the host again (the dialog's polling).
func (s *Server) backupNode(ctx context.Context, node vm.Node) vm.Node {
	if node.IsLocal() {
		return node
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	inst, ok := vm.DiscoverInstall(ctx, node.SSHHost, node.Password)
	if !ok {
		return node
	}
	if inst.BackupDir != node.BackupDir || inst.BackupOnRoot != node.BackupOnRoot || inst.BackupSameAsDisks != node.BackupSameAsDisks {
		node.BackupDir, node.BackupOnRoot, node.BackupSameAsDisks = inst.BackupDir, inst.BackupOnRoot, inst.BackupSameAsDisks
		if err := vm.SetBackupFolder(s.configPath, s.vmsDir, node.Name, node.BackupDir, node.BackupOnRoot, node.BackupSameAsDisks); err != nil {
			log.Printf("keeping the backup folder of %s: %v", node.Name, err)
		}
	}
	if !reflect.DeepEqual(inst.BackupSchedule, node.BackupSchedule) {
		node.BackupSchedule = inst.BackupSchedule
		if err := vm.SetBackupSchedule(s.configPath, s.vmsDir, node.Name, node.BackupSchedule); err != nil {
			log.Printf("keeping the backup schedule of %s: %v", node.Name, err)
		}
	}
	return node
}

// handleListBackups returns the VM's backups on its host, the host's backup
// folder and schedule, the VM's scheduled-backup settings and last result,
// and the job running on the VM, if any.
func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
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
	if r.Header.Get("X-Dockerhv-Poll") == "" {
		node = s.backupNode(r.Context(), node)
	}
	resp := struct {
		Node     string           `json:"node"`
		Status   string           `json:"status"`
		Folder   string           `json:"folder"`
		Host     string           `json:"host,omitempty"`
		Backups  []vm.BackupEntry `json:"backups"`
		Warnings []string         `json:"warnings"`
		Error    string           `json:"error,omitempty"`
		Job      *vmJob           `json:"job"`
		Sched    backupSchedInfo  `json:"sched"`
	}{Node: node.Name, Folder: node.BackupDir, Backups: []vm.BackupEntry{}, Warnings: vm.BackupFolderWarnings(node), Job: s.job(node, name)}
	resp.Sched = s.backupSchedInfo(r.Context(), node, cli, name, r.Header.Get("X-Dockerhv-Poll") == "")
	if current, err := docker.GetVM(r.Context(), cli, name); err == nil {
		resp.Status = current.Status
	}
	if node.BackupDir != "" {
		entries, host, err := vm.ListBackups(r.Context(), cli, node, name)
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.Backups, resp.Host = entries, host
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleBackupVM starts a cold backup. A running VM is refused unless the
// caller allows stopping it; it is then shut down cleanly, backed up and
// started again, also when the backup fails.
func (s *Server) handleBackupVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body struct {
		Stop bool `json:"stop"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	node = s.backupNode(r.Context(), node)
	if node.BackupDir == "" {
		http.Error(w, vm.ErrNoBackupFolder.Error(), http.StatusConflict)
		return
	}
	current, err := docker.GetVM(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	wasRunning := current.Status == "running"
	if !wasRunning && !stoppedStates[current.Status] {
		http.Error(w, fmt.Sprintf("%s is %s; wait until it is running or stopped", name, current.Status), http.StatusConflict)
		return
	}
	if wasRunning && !body.Stop {
		http.Error(w, name+" is running: a backup needs it stopped", http.StatusConflict)
		return
	}
	// Checked before the VM is shut down, so a folder that can't take the
	// backup never costs the VM a restart.
	if _, err := vm.CheckBackupFolder(r.Context(), cli, node); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	first := "Backing up"
	if wasRunning {
		first = "Stopping the VM"
	}
	if err := s.startJob(r.Context(), node, cli, name, "backup", first); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	detail := ""
	if wasRunning {
		detail = "stopped for it"
	}
	s.runJob(node, name, jobAuditEntry(r, "Back up VM", name, detail), func(ctx context.Context) error {
		if wasRunning {
			if err := docker.StopVM(ctx, cli, name); err != nil {
				return fmt.Errorf("stopping %s: %w", name, err)
			}
			s.setJobStep(node, name, "Backing up")
		}
		_, err := vm.BackupVM(ctx, cli, node, name, true, s.version)
		if wasRunning {
			s.setJobStep(node, name, "Starting the VM")
			if startErr := docker.StartVM(ctx, cli, name); startErr != nil {
				return errors.Join(err, fmt.Errorf("starting %s again: %w", name, startErr))
			}
		}
		return err
	})
	w.WriteHeader(http.StatusAccepted)
}

// handleRestoreBackup puts a stopped VM back as it was in a backup and
// recreates its container from the restored vm.json: MAC, IP addresses,
// network and UUID come back exactly as they were, never changed.
func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	base := r.PathValue("backup")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := vm.ValidateBackupName(base); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body struct {
		BackupFirst bool `json:"backup_first"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	node = s.backupNode(r.Context(), node)
	current, err := docker.GetVM(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if !stoppedStates[current.Status] {
		http.Error(w, fmt.Sprintf("stop %s before restoring it (it is %s)", name, current.Status), http.StatusConflict)
		return
	}
	if _, err := vm.CheckBackupFolder(r.Context(), cli, node); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	first := "Restoring"
	if body.BackupFirst {
		first = "Backing up the current state"
	}
	if err := s.startJob(r.Context(), node, cli, name, "restore", first); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.setJobBackup(node, name, base)
	s.runJob(node, name, jobAuditEntry(r, "Restore backup", name, "backup "+base), func(ctx context.Context) error {
		if body.BackupFirst {
			if _, err := vm.BackupVM(ctx, cli, node, name, true, s.version); err != nil {
				return fmt.Errorf("backing up the current state first (nothing was restored): %w", err)
			}
			s.setJobStep(node, name, "Restoring")
		}
		if err := vm.RestoreVM(ctx, cli, node, name, base); err != nil {
			return err
		}
		s.setJobStep(node, name, "Recreating the container")
		req, err := vm.LoadMeta(ctx, cli, node, name)
		if err != nil {
			return fmt.Errorf("reading the restored vm.json: %w", err)
		}
		req.Name = name
		if _, err := s.recreateStoppedVM(ctx, cli, node, req); err != nil {
			return fmt.Errorf("the files are restored, but recreating the container failed (Recover can retry): %w", err)
		}
		return nil
	})
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleDeleteBackup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	base := r.PathValue("backup")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := vm.ValidateBackupName(base); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err := s.vmBusy(r.Context(), node, cli, name); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	node = s.backupNode(r.Context(), node)
	if err := vm.DeleteBackup(r.Context(), cli, node, name, base); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetBackupFolder checks a host's backup folder by writing, reading
// and deleting a file there as the backup helper would, and saves it only
// if that works. A folder on the system disk or on the VM disks' own disk
// is accepted; the backup list warns about it (vm.BackupFolderWarnings).
func (s *Server) handleSetBackupFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Node   string `json:"node"`
		Folder string `json:"folder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateBackupDir(body.Folder); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(body.Node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if node.DisksRoot == "" {
		http.Error(w, "set the disks folder of "+node.Name+" first", http.StatusConflict)
		return
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	check, err := docker.CheckBackupFolder(r.Context(), cli, body.Folder, node.DisksRoot)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !node.IsLocal() {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if inst, ok := vm.DiscoverInstall(ctx, node.SSHHost, node.Password); ok {
			version, _ := vm.DiscoverVersion(ctx, node.SSHHost, node.Password)
			if !vm.VersionAtLeast(version, vm.RemoteBackupFolderSince) {
				http.Error(w, fmt.Sprintf("%s runs GODockerHV %s: update it to %s or later to set its backup folder from here (or set it in that host's own dashboard)", node.Name, version, vm.RemoteBackupFolderSince), http.StatusConflict)
				return
			}
			if err := vm.SetRemoteBackupFolder(ctx, node.SSHHost, node.Password, inst, body.Folder, check.OnRoot, check.SameAsDisks); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	if err := vm.SetBackupFolder(s.configPath, s.vmsDir, node.Name, body.Folder, check.OnRoot, check.SameAsDisks); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"host": check.Host, "free": check.Free})
}
