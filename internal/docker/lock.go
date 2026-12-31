package docker

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
)

// A VM lock is a never-started container named after the VM. Docker
// refuses a second container with the same name, so the lock holds across
// everyone who touches the host's VMs: this app, another app managing the
// same host (desktop and service), and the backup helper.
const lockPrefix = "godockerhv-lock-"

const (
	lockKindLabel   = "godockerhv.lock.kind"
	lockOwnerLabel  = "godockerhv.lock.owner"
	lockSinceLabel  = "godockerhv.lock.since"
	lockHolderLabel = "godockerhv.lock.holder"
	// jobVMLabel marks the helper containers doing a VM's backup or
	// restore: while one runs, that VM's lock is alive whoever holds it.
	jobVMLabel = "godockerhv.job.vm"
)

// A lock is only as alive as its holder: nothing left behind by a crash,
// a kill or a restart may keep a VM from starting. A lock held by another
// machine's app can't be checked from here; it counts while a helper of
// its job runs, and for foreignGrace (the steps between helpers, such as
// stopping the VM) after it was taken.
const foreignGrace = 10 * time.Minute

// VMLock says who holds a VM and for what.
type VMLock struct {
	Kind   string // "backup" | "restore"
	Owner  string // "app" | "schedule"
	Since  time.Time
	Holder string // "proc:<machine id>:<boot id>:<pid>:<start>" or "container:<name>"
}

func (l VMLock) Error(name string) error {
	who := "this app or another one managing this host"
	if l.Owner == "schedule" {
		who = "the host's scheduled backups"
	}
	return fmt.Errorf("%s is busy: a %s by %s is running since %s", name, l.Kind, who, l.Since.Local().Format("2006-01-02 15:04"))
}

// LockVM takes a VM for a backup or restore; it fails when someone else
// holds it and is still at it. owner "schedule" is the host's backup
// helper container, anything else a process of this machine. unlock releases
// this lock and no other, though one may have the same name by then; while
// the host can't be reached it keeps trying in the background, since a lock
// held by a live process never ends by itself.
func LockVM(ctx context.Context, cli *client.Client, name, kind, owner string) (unlock func(), err error) {
	holder := procHolder()
	if owner == "schedule" {
		holder = "container:" + BackupHelperName
	}
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := cli.ContainerCreate(ctx,
			&container.Config{
				Image: ManagedImage,
				Cmd:   []string{"true"},
				Labels: map[string]string{
					lockKindLabel:   kind,
					lockOwnerLabel:  owner,
					lockSinceLabel:  time.Now().UTC().Format(time.RFC3339),
					lockHolderLabel: holder,
				},
			},
			&container.HostConfig{NetworkMode: "none"}, nil, nil, lockPrefix+name)
		if err == nil {
			return func() { releaseLock(cli, name, resp.ID) }, nil
		}
		if !errdefs.IsConflict(err) {
			return nil, fmt.Errorf("locking %s: %w", name, err)
		}
		held, ok, lerr := VMLocked(ctx, cli, name)
		if lerr != nil {
			return nil, lerr
		}
		if ok {
			return nil, held.Error(name)
		}
	}
	return nil, fmt.Errorf("locking %s: the lock keeps coming back", name)
}

const (
	unlockTimeout = 15 * time.Second
	unlockRetry   = 10 * time.Second
	unlockTries   = 360 // an hour
)

func releaseLock(cli *client.Client, name, id string) {
	if err := removeLock(cli, id); err != nil {
		log.Printf("unlocking %s: %v, trying again", name, err)
		go func() {
			for range unlockTries {
				time.Sleep(unlockRetry)
				if err = removeLock(cli, id); err == nil {
					return
				}
			}
			log.Printf("unlocking %s: giving up: %v", name, err)
		}()
	}
}

func removeLock(cli *client.Client, id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), unlockTimeout)
	defer cancel()
	if err := cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
		return err
	}
	return nil
}

// VMLocked returns the VM's lock, if someone holds it and is still at
// it. A lock whose holder is gone is removed.
func VMLocked(ctx context.Context, cli *client.Client, name string) (VMLock, bool, error) {
	insp, err := cli.ContainerInspect(ctx, lockPrefix+name)
	if err != nil {
		if client.IsErrNotFound(err) {
			return VMLock{}, false, nil
		}
		return VMLock{}, false, fmt.Errorf("checking the lock of %s: %w", name, err)
	}
	labels := insp.Config.Labels
	l := VMLock{Kind: labels[lockKindLabel], Owner: labels[lockOwnerLabel], Holder: labels[lockHolderLabel]}
	l.Since, _ = time.Parse(time.RFC3339, labels[lockSinceLabel])
	if lockAlive(ctx, cli, name, l) {
		return l, true, nil
	}
	// By ID, not by name: someone else may have removed this dead lock and
	// taken a fresh one under the same name since it was inspected.
	err = cli.ContainerRemove(ctx, insp.ID, container.RemoveOptions{Force: true})
	if err != nil && !client.IsErrNotFound(err) {
		return VMLock{}, false, fmt.Errorf("unlocking %s: %w", name, err)
	}
	return VMLock{}, false, nil
}

func lockAlive(ctx context.Context, cli *client.Client, name string, l VMLock) bool {
	running, err := cli.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(filters.Arg("label", jobVMLabel+"="+name))})
	if err != nil || len(running) > 0 {
		return true
	}
	kind, id, _ := strings.Cut(l.Holder, ":")
	switch kind {
	case "proc":
		return procHolderAlive(id, l.Since, time.Now())
	case "container":
		insp, err := cli.ContainerInspect(ctx, id)
		if err != nil {
			return !client.IsErrNotFound(err)
		}
		started, _ := time.Parse(time.RFC3339Nano, insp.State.StartedAt)
		return insp.State.Running && !started.After(l.Since.Add(time.Second))
	}
	return false // a lock from before holders were recorded
}

// procHolderAlive says whether the process named by a procHolder id
// ("<machine id>:<boot id>:<pid>:<start>") still runs.
func procHolderAlive(id string, since, now time.Time) bool {
	f := strings.Split(id, ":")
	if len(f) != 4 {
		return false
	}
	if f[0] == "" || f[0] != machineID() {
		return now.Sub(since) < foreignGrace
	}
	pid, _ := strconv.Atoi(f[2])
	return f[1] == bootID() && pid > 0 && procStart(pid) == f[3]
}

// procHolder names this process so that another process of this machine
// can tell whether it still runs: PID and start time, since PIDs are
// reused, and the boot, since both restart with the machine.
func procHolder() string {
	return fmt.Sprintf("proc:%s:%s:%d:%s", machineID(), bootID(), os.Getpid(), procStart(os.Getpid()))
}

// lockHostRoot is where the host's / is seen. The backup helper sets it
// to its read-only mount of the host, and runs in the host's PID
// namespace, so it judges this app's "proc:" locks like the app does
// instead of as another machine's.
var lockHostRoot = "/"

// SetLockHostRoot is for the backup helper: see lockHostRoot.
func SetLockHostRoot(root string) { lockHostRoot = root }

func machineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(filepath.Join(lockHostRoot, p)); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// procStart is the process's start time in clock ticks since boot (field
// 22 of /proc/<pid>/stat), "" if there is no such process.
func procStart(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

// UnlockOwned releases every lock held by owner. The backup helper calls
// it when it starts: there is one per host, so its locks left from before
// are its own and dead.
func UnlockOwned(ctx context.Context, cli *client.Client, owner string) error {
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return err
	}
	for _, c := range list {
		if strings.HasPrefix(containerName(c), lockPrefix) && c.Labels[lockOwnerLabel] == owner {
			removeLock(cli, c.ID)
		}
	}
	return nil
}
