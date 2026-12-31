package docker

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
)

// BackupHelperName runs `dockerhv backup` (internal/backupsched): the
// host's scheduled backups. It is separate from the autostart helper, which
// is on the critical path after a restart and must not be broken by a bug
// in backups.
const BackupHelperName = "godockerhv-backup"

// BackupHostRoot is where the host's / is mounted (read-only) in the backup
// helper, to read config.json, each VM's vm.json and the host's time zone.
const BackupHostRoot = "/host"

// backupStatusFile is in the helper's state volume; the app reads it from
// the container, so the same works for a host reached over SSH.
const backupStatusFile = "/state/status.json"

// BackupSettings are a VM's own scheduled-backup settings, in its vm.json.
type BackupSettings struct {
	Enabled bool `json:"enabled"`
	MayStop bool `json:"may_stop"` // a running VM is shut down for its backup and started again
	Keep    int  `json:"keep"`     // scheduled backups kept; 0 means DefaultBackupKeep
}

const DefaultBackupKeep = 7

// KeepOrDefault is how many scheduled backups to keep.
func (b BackupSettings) KeepOrDefault() int {
	if b.Keep <= 0 {
		return DefaultBackupKeep
	}
	return b.Keep
}

// BackupRun is the outcome of a VM's last scheduled backup.
type BackupRun struct {
	Time    time.Time `json:"time"`
	Result  string    `json:"result"` // "ok" | "failed" | "skipped" | "missed" | "running"
	Message string    `json:"message,omitempty"`
	Backup  string    `json:"backup,omitempty"` // base name of the backup written
	Size    int64     `json:"size,omitempty"`
	LastOK  time.Time `json:"last_ok"` // the last scheduled backup that worked, kept across later results
}

// BackupCurrent is the VM the helper is working on. It is recorded before
// the VM is shut down, so a helper killed half-way knows on its next start
// which VM to start again.
type BackupCurrent struct {
	VM         string    `json:"vm"`
	WasRunning bool      `json:"was_running"`
	Started    time.Time `json:"started"`
}

// BackupStatus is the helper's status.json.
type BackupStatus struct {
	Updated time.Time            `json:"updated"` // schedule slots up to here are done (run or missed)
	Next    time.Time            `json:"next"`    // zero when no schedule is set
	Current *BackupCurrent       `json:"current,omitempty"`
	Slot    time.Time            `json:"slot,omitzero"`     // the slot under way
	Pending []string             `json:"pending,omitempty"` // its VMs still to back up
	Opening bool                 `json:"opening,omitempty"` // Pending isn't made yet: Docker or a disk isn't there
	VMs     map[string]BackupRun `json:"vms"`
	// The VMs with scheduled backups when they were last read; nil from a
	// helper that didn't keep them.
	Included []string `json:"included"`
}

func backupHelperSpec(configPath string) helperSpec {
	return helperSpec{
		name:         BackupHelperName,
		versionLabel: "godockerhv.backup.version",
		binaryLabel:  "godockerhv.backup.binary",
		cmd:          "backup",
		args:         []string{"--config", configPath},
		volume:       "godockerhv-backup",
	}
}

func ensureBackupHelper(ctx context.Context, cli *client.Client, exe, build, configPath string) error {
	return ensureHelper(ctx, cli, backupHelperSpec(configPath), exe, build, func(hc *container.HostConfig) {
		hc.NetworkMode = "none"
		// The host's PIDs, so a lock held by an app process of this host
		// can be checked (see lockHostRoot).
		hc.PidMode = "host"
		hc.Mounts = append(hc.Mounts, mount.Mount{
			Type: mount.TypeBind, Source: "/", Target: BackupHostRoot, ReadOnly: true,
			BindOptions: &mount.BindOptions{Propagation: mount.PropagationRSlave},
		})
	})
}

// EnsureBackupHelper makes sure BackupHelperName runs this app's binary
// with configPath, the host path of this app's config.json.
func EnsureBackupHelper(ctx context.Context, cli *client.Client, exe, version, configPath string) error {
	build, err := localBuild(exe, version)
	if err != nil {
		return err
	}
	return ensureBackupHelper(ctx, cli, exe, build, configPath)
}

// EnsureRemoteBackupHelper is EnsureBackupHelper for a host reached over
// SSH, running the binary and config.json of the GODockerHV installed there.
func EnsureRemoteBackupHelper(ctx context.Context, cli *client.Client, sshHost, password, exe, configPath string) error {
	build, err := readRemoteBuild(ctx, sshHost, password, exe)
	if err != nil {
		return err
	}
	return ensureBackupHelper(ctx, cli, exe, build, configPath)
}

// RefreshBackupHelper replaces an existing backup helper that runs another
// build, keeping its config.json; it never creates one.
func RefreshBackupHelper(ctx context.Context, cli *client.Client, exe, version string) error {
	insp, exists, err := inspectHelper(ctx, cli, BackupHelperName)
	if !exists {
		return err
	}
	cmd := insp.Config.Cmd
	if len(cmd) != 4 || cmd[2] != "--config" {
		return fmt.Errorf("%s has an unexpected command %v", BackupHelperName, cmd)
	}
	return EnsureBackupHelper(ctx, cli, exe, version, cmd[3])
}

// RemoveBackupHelper removes the helper once the host has no schedule. Its
// volume stays, with the last results. A helper in the middle of a backup
// is left alone: it alone starts the VM it shut down again, and without a
// schedule it then does nothing.
func RemoveBackupHelper(ctx context.Context, cli *client.Client) error {
	exists, running, err := BackupHelperRunning(ctx, cli)
	if err != nil {
		return fmt.Errorf("checking %s: %w", BackupHelperName, err)
	}
	if !exists {
		return nil
	}
	st, ok, err := ReadBackupStatus(ctx, cli)
	if err != nil {
		return fmt.Errorf("checking for a running backup: %w", err)
	}
	if ok && st.Current != nil {
		if running {
			return nil
		}
		if err := cli.ContainerStart(ctx, BackupHelperName, container.StartOptions{}); err != nil {
			return fmt.Errorf("starting %s to finish what it left: %w", BackupHelperName, err)
		}
		return nil
	}
	err = cli.ContainerRemove(ctx, BackupHelperName, container.RemoveOptions{Force: true})
	if err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing %s: %w", BackupHelperName, err)
	}
	return nil
}

// BackupHelperRunning reports whether the host's backup helper exists and
// runs.
func BackupHelperRunning(ctx context.Context, cli *client.Client) (exists, running bool, err error) {
	insp, err := cli.ContainerInspect(ctx, BackupHelperName)
	if err != nil {
		if client.IsErrNotFound(err) {
			return false, false, nil
		}
		return false, false, err
	}
	return true, insp.State != nil && insp.State.Running, nil
}

// ReadBackupStatus reads the helper's status.json; ok is false when there
// is no helper or it has written nothing yet.
func ReadBackupStatus(ctx context.Context, cli *client.Client) (st BackupStatus, ok bool, err error) {
	rc, _, err := cli.CopyFromContainer(ctx, BackupHelperName, backupStatusFile)
	if err != nil {
		if client.IsErrNotFound(err) {
			return st, false, nil
		}
		return st, false, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	if _, err := tr.Next(); err != nil {
		return st, false, fmt.Errorf("reading %s: %w", backupStatusFile, err)
	}
	data, err := io.ReadAll(io.LimitReader(tr, 4<<20))
	if err != nil {
		return st, false, fmt.Errorf("reading %s: %w", backupStatusFile, err)
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, false, fmt.Errorf("parsing %s: %w", backupStatusFile, err)
	}
	return st, true, nil
}
