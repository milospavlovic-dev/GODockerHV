// Package backupsched is `dockerhv backup`, run as the godockerhv-backup
// container (see docker.EnsureBackupHelper): at the times the host's
// config.json schedules, it backs up the VMs whose vm.json includes them,
// one by one, and keeps each VM's last N scheduled backups.
//
// A slot that passed while the host or the helper was down is reported as
// missed, never made up later: that would shut VMs down in the middle of
// the day.
package backupsched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

const (
	tick = 30 * time.Second
	// grace is how late a slot may still run: a helper restarted a few
	// minutes after it (an upgrade) still does it.
	grace = 10 * time.Minute
	owner = "schedule"
)

// Next returns the first slot of s strictly after t, in t's location.
func Next(s vm.BackupSchedule, t time.Time) time.Time {
	var hh, mm int
	fmt.Sscanf(s.Time, "%d:%d", &hh, &mm)
	for d := 0; d <= 7; d++ {
		at := time.Date(t.Year(), t.Month(), t.Day()+d, hh, mm, 0, 0, t.Location())
		if at.After(t) && slices.Contains(s.Days, int(at.Weekday())) {
			return at
		}
	}
	return time.Time{}
}

// VM is one VM as the scheduler sees it.
type VM struct {
	Name     string
	Order    int
	Settings docker.BackupSettings
	Config   []byte // vm.json
}

// Plan returns the included VMs in the order they are backed up: by
// autostart order, then the unordered ones by name.
func Plan(vms []VM) []VM {
	var out []VM
	for _, v := range vms {
		if v.Settings.Enabled {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Order > 0) != (b.Order > 0) {
			return a.Order > 0
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Name < b.Name
	})
	return out
}

type runner struct {
	cli        *client.Client
	configPath string // as seen in this container (under the host root)
	hostRoot   string
	statusPath string
	appVersion string
	st         docker.BackupStatus
}

// UseHostZone makes this process keep the host's time (the container has
// none), so "02:00" is the host's 02:00.
func UseHostZone(hostRoot string) {
	if data, err := os.ReadFile(filepath.Join(hostRoot, "etc/localtime")); err == nil {
		if loc, err := time.LoadLocationFromTZData("Local", data); err == nil {
			time.Local = loc
		}
	}
}

// Run is the helper's main loop. configPath is the host path of the
// app's config.json, hostRoot where the host's / is mounted, stateDir the
// helper's volume.
func Run(ctx context.Context, cli *client.Client, configPath, hostRoot, stateDir, appVersion string) error {
	r := &runner{
		cli:        cli,
		configPath: filepath.Join(hostRoot, configPath),
		hostRoot:   hostRoot,
		statusPath: filepath.Join(stateDir, "status.json"),
		appVersion: appVersion,
	}
	r.load()
	docker.SetLockHostRoot(hostRoot)
	if err := docker.UnlockOwned(ctx, cli, owner); err != nil {
		log.Printf("releasing old locks: %v", err)
	}
	r.recover(ctx)

	for ctx.Err() == nil {
		now := time.Now()
		sched := r.schedule()
		if sched == nil {
			r.st.Updated, r.st.Next = now, time.Time{}
			r.save()
			sleep(ctx, tick)
			continue
		}
		from := r.st.Updated
		if from.IsZero() || from.After(now) {
			from = now
		}
		due := Next(*sched, from)
		if due.After(now) {
			r.st.Updated, r.st.Next = now, due
			r.save()
			sleep(ctx, min(tick, max(time.Second, due.Sub(now))))
			continue
		}
		// Marked done before it runs, so a helper killed half-way doesn't
		// start the whole slot over.
		r.st.Updated, r.st.Next = due, due
		r.save()
		if now.Sub(due) > grace {
			log.Printf("missed the backups of %s", due.Format("2006-01-02 15:04"))
			r.markMissed(ctx, due)
			continue
		}
		log.Printf("scheduled backups of %s", due.Format("2006-01-02 15:04"))
		r.runSlot(ctx, due)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (r *runner) config() vm.Config {
	var cfg vm.Config
	if data, err := os.ReadFile(r.configPath); err != nil {
		log.Printf("reading config: %v", err)
	} else if err := json.Unmarshal(data, &cfg); err != nil {
		log.Printf("reading config: %v", err)
	}
	return cfg
}

func (r *runner) schedule() *vm.BackupSchedule {
	s := r.config().BackupSchedule
	if s == nil || vm.ValidateBackupSchedule(*s) != nil {
		return nil
	}
	return s
}

func (r *runner) node(cfg vm.Config) vm.Node {
	return vm.Node{
		Name: vm.LocalNodeName, DisksRoot: cfg.DisksRoot,
		BackupDir: cfg.BackupDir, BackupOnRoot: cfg.BackupOnRoot, BackupSameAsDisks: cfg.BackupSameAsDisks,
	}
}

// list reads every VM's settings from its vm.json, through the host root.
func (r *runner) list(ctx context.Context) ([]VM, error) {
	vms, err := docker.ListVMs(ctx, r.cli)
	if err != nil {
		return nil, err
	}
	var out []VM
	for _, v := range vms {
		entry := VM{Name: v.Name}
		if f := v.MetaFile(); f != "" {
			if data, err := os.ReadFile(filepath.Join(r.hostRoot, f)); err == nil {
				meta := docker.ParseMeta(data)
				entry.Order, entry.Settings, entry.Config = meta.AutostartOrder, meta.Backup, data
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r *runner) markMissed(ctx context.Context, slot time.Time) {
	vms, err := r.list(ctx)
	if err != nil {
		log.Printf("listing VMs: %v", err)
		return
	}
	for _, v := range Plan(vms) {
		r.record(v.Name, docker.BackupRun{Time: slot, Result: "missed", Message: "the host or its backup helper was down at that time"})
	}
	r.save()
}

func (r *runner) runSlot(ctx context.Context, slot time.Time) {
	vms, err := r.list(ctx)
	if err != nil {
		log.Printf("listing VMs: %v", err)
		return
	}
	present := map[string]bool{}
	for _, v := range vms {
		present[v.Name] = true
	}
	for name := range r.st.VMs {
		if !present[name] {
			delete(r.st.VMs, name)
		}
	}
	for _, v := range Plan(vms) {
		if ctx.Err() != nil {
			return
		}
		run := r.backupOne(ctx, v)
		log.Printf("%s: %s %s", v.Name, run.Result, run.Message)
		r.record(v.Name, run)
		r.save()
	}
}

// backupOne never shuts a VM down before the folder is known to take the
// backup, and always starts one it shut down, also after a failure.
func (r *runner) backupOne(ctx context.Context, v VM) docker.BackupRun {
	run := docker.BackupRun{Time: time.Now()}
	fail := func(result string, err error) docker.BackupRun {
		run.Result, run.Message = result, err.Error()
		return run
	}
	cfg := r.config()
	node := r.node(cfg)
	if node.BackupDir == "" {
		return fail("failed", vm.ErrNoBackupFolder)
	}
	cur, err := docker.GetVM(ctx, r.cli, v.Name)
	if err != nil {
		return fail("failed", err)
	}
	wasRunning := cur.Status == "running"
	switch {
	case wasRunning && !v.Settings.MayStop:
		return fail("skipped", errors.New("the VM was running and may not be shut down for backups"))
	case !wasRunning && !stopped[cur.Status]:
		return fail("skipped", fmt.Errorf("the VM was %s", cur.Status))
	}
	if err := docker.LockVM(ctx, r.cli, v.Name, "backup", owner); err != nil {
		return fail("skipped", err)
	}
	defer docker.UnlockVM(context.Background(), r.cli, v.Name)
	if _, err := vm.CheckBackupFolder(ctx, r.cli, node); err != nil {
		return fail("failed", err)
	}

	r.st.Current = &docker.BackupCurrent{VM: v.Name, WasRunning: wasRunning, Started: run.Time}
	r.save()
	// A helper stopped while Docker shuts the VM down leaves Current behind:
	// Docker finishes that shutdown without us, and the next start of the
	// helper (recover) starts the VM again.
	settled := !wasRunning
	defer func() {
		if settled || ctx.Err() == nil {
			r.st.Current = nil
			r.save()
		}
	}()
	if wasRunning {
		if err := docker.StopVM(ctx, r.cli, v.Name); err != nil {
			return fail("failed", fmt.Errorf("stopping the VM: %w", err))
		}
	}
	note, err := vm.BackupVMWithConfig(ctx, r.cli, node, v.Name, v.Config, false, r.appVersion)
	if wasRunning {
		// Not ctx: the VM comes back even when the helper is being stopped.
		if startErr := docker.StartVM(context.Background(), r.cli, v.Name); startErr != nil {
			err = errors.Join(err, fmt.Errorf("starting the VM again: %w", startErr))
		} else {
			settled = true
		}
	}
	if err != nil {
		return fail("failed", err)
	}
	run.Result, run.Backup, run.Size, run.LastOK = "ok", note.Name, note.Size, note.Created
	if deleted, err := vm.PruneScheduled(ctx, r.cli, node, v.Name, v.Settings.KeepOrDefault()); err != nil {
		run.Message = fmt.Sprintf("backed up, but old backups were not deleted: %v", err)
	} else if len(deleted) > 0 {
		log.Printf("%s: deleted old backups %v", v.Name, deleted)
	}
	return run
}

var stopped = map[string]bool{"created": true, "exited": true, "dead": true}

// recover finishes what a helper killed half-way left: the VM it had shut
// down is started again.
func (r *runner) recover(ctx context.Context) {
	cur := r.st.Current
	if cur == nil {
		return
	}
	r.st.Current = nil
	msg := "the backup helper stopped in the middle of this backup"
	if cur.WasRunning {
		// Docker may still be shutting it down for the request that the old
		// helper no longer waits for.
		deadline := time.Now().Add(time.Duration(docker.StopTimeoutSeconds+30) * time.Second)
		v, err := docker.GetVM(ctx, r.cli, cur.VM)
		for err == nil && v.Status == "running" && time.Now().Before(deadline) && ctx.Err() == nil {
			sleep(ctx, 5*time.Second)
			v, err = docker.GetVM(ctx, r.cli, cur.VM)
		}
		if err == nil && stopped[v.Status] {
			if err := docker.StartVM(ctx, r.cli, cur.VM); err != nil {
				msg += fmt.Sprintf("; starting the VM again failed: %v", err)
			} else {
				msg += "; the VM was started again"
			}
		}
	}
	log.Printf("%s: %s", cur.VM, msg)
	r.record(cur.VM, docker.BackupRun{Time: cur.Started, Result: "failed", Message: msg})
	r.save()
}

func (r *runner) record(name string, run docker.BackupRun) {
	if r.st.VMs == nil {
		r.st.VMs = map[string]docker.BackupRun{}
	}
	if run.LastOK.IsZero() {
		run.LastOK = r.st.VMs[name].LastOK
	}
	r.st.VMs[name] = run
}

func (r *runner) load() {
	data, err := os.ReadFile(r.statusPath)
	if err != nil {
		return
	}
	if err := json.Unmarshal(data, &r.st); err != nil {
		log.Printf("reading %s: %v", r.statusPath, err)
	}
}

func (r *runner) save() {
	data, _ := json.MarshalIndent(r.st, "", "  ")
	tmp := r.statusPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("writing %s: %v", tmp, err)
		return
	}
	if err := os.Rename(tmp, r.statusPath); err != nil {
		log.Printf("writing %s: %v", r.statusPath, err)
	}
}
