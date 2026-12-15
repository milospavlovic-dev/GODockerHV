package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

// BackupSchedule is when a host's backup helper backs up the VMs that are
// included: at Time ("HH:MM", the host's own clock) on each weekday in
// Days (0 = Sunday).
type BackupSchedule struct {
	Time string `json:"time"`
	Days []int  `json:"days"`
}

var scheduleTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// ValidateBackupSchedule guards the time and days that SetRemoteBackupSchedule
// splices into a shell command on a remote host.
func ValidateBackupSchedule(s BackupSchedule) error {
	if !scheduleTimeRe.MatchString(s.Time) {
		return fmt.Errorf("backup time %q is not HH:MM", s.Time)
	}
	if len(s.Days) == 0 {
		return fmt.Errorf("pick at least one day for the backups")
	}
	seen := map[int]bool{}
	for _, d := range s.Days {
		if d < 0 || d > 6 || seen[d] {
			return fmt.Errorf("backup days %v are not distinct weekdays 0-6", s.Days)
		}
		seen[d] = true
	}
	return nil
}

// MaxBackupKeep caps the scheduled backups kept per VM.
const MaxBackupKeep = 365

func ValidateBackupSettings(b docker.BackupSettings) error {
	if b.Keep < 1 || b.Keep > MaxBackupKeep {
		return fmt.Errorf("backups to keep %d out of range 1-%d", b.Keep, MaxBackupKeep)
	}
	return nil
}

// SetBackupSchedule writes the host's schedule (nil = none) like
// SetBackupFolder: into config.json for this machine, into nodes.json as a
// copy for a remote host (whose own config.json holds the real one).
func SetBackupSchedule(configPath, vmsDir, nodeName string, sched *BackupSchedule) error {
	if sched != nil {
		if err := ValidateBackupSchedule(*sched); err != nil {
			return err
		}
	}
	if nodeName == "" || nodeName == LocalNodeName {
		cfg := rawConfig(configPath)
		cfg.BackupSchedule = sched
		return SaveConfig(configPath, cfg)
	}
	nodes := LoadNodes(configPath, vmsDir)
	for i := range nodes {
		if nodes[i].Name == nodeName {
			nodes[i].BackupSchedule = sched
			return SaveNodes(configPath, nodes)
		}
	}
	return fmt.Errorf("host %q not found", nodeName)
}

// RemoteBackupScheduleSince is the first version whose binary has the
// backup-schedule command and the backup helper.
const RemoteBackupScheduleSince = "v1.9.0"

// FormatBackupDays is the --days argument of `dockerhv backup-schedule`.
func FormatBackupDays(days []int) string {
	parts := make([]string, len(days))
	for i, d := range days {
		parts[i] = strconv.Itoa(d)
	}
	return strings.Join(parts, ",")
}

// ParseBackupDays reads FormatBackupDays' output.
func ParseBackupDays(s string) ([]int, error) {
	var days []int
	for _, p := range strings.Split(s, ",") {
		d, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return nil, fmt.Errorf("backup days %q: %w", s, err)
		}
		days = append(days, d)
	}
	return days, nil
}

// SetRemoteBackupSchedule writes the schedule into the config.json of the
// GODockerHV installed on a remote host, through that host's own binary.
// The schedule is validated before it reaches the shell command.
func SetRemoteBackupSchedule(ctx context.Context, sshHost, password string, inst Install, sched *BackupSchedule) error {
	args := "--off"
	if sched != nil {
		if err := ValidateBackupSchedule(*sched); err != nil {
			return err
		}
		args = fmt.Sprintf("--time %s --days %s", sched.Time, FormatBackupDays(sched.Days))
	}
	cmd := fmt.Sprintf("'%s/dockerhv' backup-schedule --config '%s/config.json' %s", inst.Dir, inst.Dir, args)
	if out, err := docker.RunSSHCommand(ctx, sshHost, password, cmd); err != nil {
		return fmt.Errorf("saving the backup schedule on that host: %v %s", err, strings.TrimSpace(out))
	}
	return nil
}

// SaveBackupSettings writes a VM's own scheduled-backup settings into its
// vm.json; the backup helper reads them at each run.
func SaveBackupSettings(ctx context.Context, cli *client.Client, node Node, name string, b docker.BackupSettings) error {
	if err := ValidateBackupSettings(b); err != nil {
		return err
	}
	req, err := LoadMeta(ctx, cli, node, name)
	if err != nil {
		return fmt.Errorf("no saved config for %s: %w", name, err)
	}
	req.Backup = &b
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling vm.json: %w", err)
	}
	if err := newFileOps(ctx, cli, node, node.DisksRoot).WriteFile(name+"/vm.json", data, 0o644); err != nil {
		return fmt.Errorf("writing vm.json of %s: %w", name, err)
	}
	return nil
}

// PruneScheduled deletes a VM's oldest scheduled backups beyond keep. Run
// only right after a successful scheduled backup, so failing backups never
// eat the last good ones. Manual and unfinished backups are never touched.
func PruneScheduled(ctx context.Context, cli *client.Client, node Node, name string, keep int) ([]string, error) {
	entries, host, err := ListBackups(ctx, cli, node, name)
	if err != nil {
		return nil, err
	}
	var deleted []string
	for _, base := range scheduledToPrune(entries, keep) {
		if err := docker.DeleteBackup(ctx, cli, node.BackupDir, host, name, base); err != nil {
			return deleted, fmt.Errorf("deleting old backup %s: %w", base, err)
		}
		deleted = append(deleted, base)
	}
	return deleted, nil
}

// scheduledToPrune takes entries newest first, as ListBackups returns them.
func scheduledToPrune(entries []BackupEntry, keep int) []string {
	var out []string
	kept := 0
	for _, e := range entries {
		if e.Manual || e.Incomplete {
			continue
		}
		if kept < keep {
			kept++
			continue
		}
		out = append(out, e.Name)
	}
	slices.Sort(out)
	return out
}
