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
	// nearSlot is when the VMs are listed on every tick again: who is
	// included must be fresh in case the slot can't read it, and a container
	// swap that was cut off is finished by listing (it must be 2 min old).
	nearSlot = 5 * time.Minute
	owner    = "schedule"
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
	Unread   error  // why vm.json could not be read
	NotYet   bool   // it may be readable in a moment: its folder is not there, or Docker didn't answer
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
	r.resume(ctx)

	var listed time.Time
	for ctx.Err() == nil {
		now := time.Now()
		sched, err := r.schedule()
		if err != nil {
			// Updated stays: a slot that passes meanwhile is run late or
			// reported as missed, not forgotten.
			log.Printf("%v", err)
			sleep(ctx, tick)
			continue
		}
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
		if sched.Since.After(from) && !sched.Since.After(now) {
			from = sched.Since
		}
		due := Next(*sched, from)
		if due.After(now) {
			r.st.Updated, r.st.Next = now, due
			if listNow(now, listed, due) {
				listCtx, cancel := context.WithTimeout(ctx, tick)
				if vms, err := r.list(listCtx); err == nil {
					r.keepIncluded(vms)
					listed = now
				}
				cancel()
			}
			r.save()
			sleep(ctx, min(tick, max(time.Second, due.Sub(now))))
			continue
		}
		// Marked done before it runs, so a helper killed half-way doesn't
		// start the whole slot over.
		r.st.Updated, r.st.Next = due, due
		r.st.Slot, r.st.Pending, r.st.Opening = due, nil, now.Sub(due) <= grace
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

// listNow says whether an idle helper lists the VMs on this tick. listed is
// the last time that worked.
func listNow(now, listed, due time.Time) bool {
	return now.Sub(listed) > grace || due.Sub(now) <= nearSlot
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (r *runner) config() (vm.Config, error) {
	var cfg vm.Config
	data, err := os.ReadFile(r.configPath)
	if err == nil {
		err = json.Unmarshal(data, &cfg)
	}
	if err != nil {
		return vm.Config{}, fmt.Errorf("reading config: %w", err)
	}
	return cfg, nil
}

func (r *runner) schedule() (*vm.BackupSchedule, error) {
	cfg, err := r.config()
	if err != nil {
		return nil, err
	}
	if s := cfg.BackupSchedule; s != nil && vm.ValidateBackupSchedule(*s) == nil {
		return s, nil
	}
	return nil, nil
}

// turnedOff says that config.json has no schedule now; one that can't be
// read doesn't count.
func (r *runner) turnedOff() bool {
	cfg, err := r.config()
	return err == nil && cfg.BackupSchedule == nil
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
			entry.read(filepath.Join(r.hostRoot, f))
		} else {
			entry.Unread, entry.NotYet = errors.New("Docker didn't say where its folder is"), true
		}
		out = append(out, entry)
	}
	return out, nil
}

func (v *VM) read(path string) {
	data, err := docker.ReadMetaFile(path)
	if err != nil {
		v.Unread, v.NotYet = err, true
		return
	}
	if data == nil {
		v.Unread = fmt.Errorf("%s is missing", path)
		return
	}
	meta := docker.ParseMeta(data)
	v.Order, v.Settings, v.Config = meta.AutostartOrder, meta.Backup, data
}

// unread returns the VMs that had scheduled backups but whose settings
// can't be read now.
func (r *runner) unread(vms []VM) []VM {
	var out []VM
	for _, v := range vms {
		if v.Unread != nil && r.included(v.Name) {
			out = append(out, v)
		}
	}
	return out
}

func (r *runner) included(name string) bool {
	return slices.Contains(r.allIncluded(), name)
}

func (r *runner) allIncluded() []string {
	if r.st.Included != nil {
		return r.st.Included
	}
	var out []string
	for name := range r.st.VMs {
		out = append(out, name)
	}
	return out
}

// keepIncluded remembers who has scheduled backups, for when that can't be
// read.
func (r *runner) keepIncluded(vms []VM) {
	names := []string{}
	for _, v := range append(Plan(vms), r.unread(vms)...) {
		names = append(names, v.Name)
	}
	r.st.Included = names
}

// markMissed doesn't wait for a disk or for Docker: a VM that can't be read
// now but had scheduled backups counts as one that missed this one.
func (r *runner) markMissed(ctx context.Context, slot time.Time) {
	var names []string
	vms, err := r.list(ctx)
	if err != nil {
		log.Printf("listing VMs: %v", err)
		names = r.allIncluded()
	} else {
		r.keepIncluded(vms)
		names = r.st.Included
	}
	for _, name := range names {
		r.record(name, docker.BackupRun{Time: slot, Result: "missed", Message: "the host or its backup helper was down at that time"})
	}
	r.save()
}

func (r *runner) runSlot(ctx context.Context, slot time.Time) {
	stop := r.heartbeat()
	defer stop()
	vms, err := r.list(ctx)
	// Docker, or the disk with the VMs, may be back in a moment.
	notYet := func(v VM) bool { return v.NotYet }
	for (err != nil || slices.ContainsFunc(r.unread(vms), notYet)) && time.Since(slot) < grace && ctx.Err() == nil {
		if err != nil {
			log.Printf("listing VMs: %v", err)
		}
		sleep(ctx, tick)
		vms, err = r.list(ctx)
	}
	if ctx.Err() != nil {
		return
	}
	r.st.Opening = false
	if err != nil {
		for _, name := range r.allIncluded() {
			r.record(name, docker.BackupRun{Time: slot, Result: "failed", Message: "listing the VMs failed: " + err.Error()})
		}
		r.save()
		return
	}
	for _, v := range r.unread(vms) {
		log.Printf("%s: %v", v.Name, v.Unread)
		r.record(v.Name, docker.BackupRun{Time: slot, Result: "failed", Message: "its settings can't be read: " + v.Unread.Error()})
	}
	r.keepIncluded(vms)
	present := map[string]bool{}
	for _, v := range vms {
		present[v.Name] = true
	}
	for name := range r.st.VMs {
		if !present[name] {
			delete(r.st.VMs, name)
		}
	}
	r.st.Slot, r.st.Pending = slot, nil
	for _, v := range Plan(vms) {
		r.st.Pending = append(r.st.Pending, v.Name)
	}
	r.save()
	r.runPending(ctx)
}

// runPending backs up the VMs of the slot that are still to do. They stay
// in the status until they are done, for resume.
func (r *runner) runPending(ctx context.Context) {
	stop := r.heartbeat()
	defer stop()
	for len(r.st.Pending) > 0 && ctx.Err() == nil {
		if r.turnedOff() {
			log.Printf("the schedule was turned off, the rest is left out")
			r.st.Pending = nil
			break
		}
		name := r.st.Pending[0]
		run := r.backupOne(ctx, name)
		if ctx.Err() != nil {
			return // recover and resume of the next helper go on from here
		}
		log.Printf("%s: %s %s", name, run.Result, run.Message)
		if run.Result != "" {
			r.record(name, run)
		}
		r.st.Pending = r.st.Pending[1:]
		r.save()
	}
	r.save()
}

// heartbeat keeps the time of a small file current while a slot runs, so
// that the next helper knows how long there was none: one that is replaced
// is killed and can't say.
func (r *runner) heartbeat() (stop func()) {
	path := r.statusPath + ".alive"
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				log.Printf("writing %s: %v", path, err)
			}
			// An empty write leaves the time of an empty file alone.
			now := time.Now()
			os.Chtimes(path, now, now)
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	return func() { close(done) }
}

// resume goes on with a slot whose helper was replaced or restarted in the
// middle, unless that took longer than a slot may be late.
func (r *runner) resume(ctx context.Context) {
	if (len(r.st.Pending) == 0 && !r.st.Opening) || ctx.Err() != nil {
		return
	}
	info, err := os.Stat(r.statusPath + ".alive")
	recent := err == nil && time.Since(info.ModTime()) < grace
	if r.st.Opening {
		// Turned off, or set again, while the slot waited: not wanted now.
		if sched, err := r.schedule(); err == nil && (sched == nil || r.st.Slot.Before(sched.Since)) {
			r.st.Opening = false
			r.save()
			return
		}
		if recent {
			log.Printf("starting the backups of %s again", r.st.Slot.Format("2006-01-02 15:04"))
			r.runSlot(ctx, r.st.Slot)
			return
		}
		r.st.Opening = false
		r.markMissed(ctx, r.st.Slot)
		return
	}
	if recent {
		log.Printf("going on with the backups of %s: %v", r.st.Slot.Format("2006-01-02 15:04"), r.st.Pending)
		r.runPending(ctx)
		return
	}
	for _, name := range r.st.Pending {
		r.record(name, docker.BackupRun{Time: r.st.Slot, Result: "missed", Message: "the host or its backup helper went down before its turn"})
	}
	r.st.Pending = nil
	r.save()
}

// backupOne never shuts a VM down before the folder is known to take the
// backup, and always starts one it shut down, also after a failure.
//
// Everything is read once the VM is held: its turn can come hours after the
// slot began, and until then anyone may start or change it. An empty Result
// means that it is no longer included.
func (r *runner) backupOne(ctx context.Context, name string) docker.BackupRun {
	run := docker.BackupRun{Time: time.Now()}
	fail := func(result string, err error) docker.BackupRun {
		run.Result, run.Message = result, err.Error()
		return run
	}
	cfg, err := r.config()
	if err != nil {
		return fail("failed", err)
	}
	node := r.node(cfg)
	if node.BackupDir == "" {
		return fail("failed", vm.ErrNoBackupFolder)
	}
	unlock, err := docker.LockVM(ctx, r.cli, name, "backup", owner)
	if err != nil {
		return fail("skipped", err)
	}
	defer unlock()
	cur, err := docker.GetVM(ctx, r.cli, name)
	if err != nil {
		return fail("failed", err)
	}
	v := VM{Name: name}
	if f := cur.MetaFile(); f != "" {
		v.read(filepath.Join(r.hostRoot, f))
	}
	if v.Unread != nil {
		return fail("failed", fmt.Errorf("its settings can't be read: %w", v.Unread))
	}
	if !v.Settings.Enabled {
		return run
	}
	wasRunning := cur.Status == "running"
	switch {
	case wasRunning && !v.Settings.MayStop:
		return fail("skipped", errors.New("the VM was running and may not be shut down for backups"))
	case !wasRunning && !stopped[cur.Status]:
		return fail("skipped", fmt.Errorf("the VM was %s", cur.Status))
	}
	if _, err := vm.CheckBackupFolder(ctx, r.cli, node); err != nil {
		return fail("failed", err)
	}

	r.st.Current = &docker.BackupCurrent{VM: name, WasRunning: wasRunning, Started: run.Time}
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
	var note vm.BackupNote
	if wasRunning {
		if err = docker.StopVM(ctx, r.cli, name); err != nil {
			err = fmt.Errorf("stopping the VM: %w", err)
		}
	}
	if err == nil {
		note, err = vm.BackupVMWithConfig(ctx, r.cli, node, name, v.Config, false, r.appVersion)
	}
	if wasRunning {
		// Not ctx: the VM comes back even when the helper is being stopped.
		if startErr := r.bringBack(context.Background(), name); startErr != nil {
			err = errors.Join(err, startErr)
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

// bringBack starts a VM that was shut down for its backup. Docker may still
// be shutting it down, for a request that failed or that nobody waits for.
func (r *runner) bringBack(ctx context.Context, name string) error {
	deadline := time.Now().Add(time.Duration(docker.StopTimeoutSeconds+30) * time.Second)
	v, err := docker.GetVM(ctx, r.cli, name)
	for (err != nil || v.Status == "running") && time.Now().Before(deadline) && ctx.Err() == nil {
		sleep(ctx, 5*time.Second)
		v, err = docker.GetVM(ctx, r.cli, name)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && !stopped[v.Status] {
		return nil
	}
	for range 3 {
		if err = docker.StartVM(ctx, r.cli, name); err == nil {
			return nil
		}
		sleep(ctx, 10*time.Second)
	}
	return fmt.Errorf("starting the VM again: %w", err)
}

// recover finishes what a helper killed half-way left: the VM it had shut
// down is started again.
func (r *runner) recover(ctx context.Context) {
	cur := r.st.Current
	if cur == nil {
		return
	}
	msg := "the backup helper stopped in the middle of this backup"
	if cur.WasRunning {
		if err := r.bringBack(ctx, cur.VM); err != nil {
			msg += "; " + err.Error()
		} else {
			msg += "; the VM runs again"
		}
	}
	if ctx.Err() != nil {
		return // Current stays for the next helper
	}
	r.st.Current = nil
	if len(r.st.Pending) > 0 && r.st.Pending[0] == cur.VM {
		r.st.Pending = r.st.Pending[1:]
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
