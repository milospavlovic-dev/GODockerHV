package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

// BackupNote is the .json written next to each archive. A backup exists
// only once its note does.
type BackupNote struct {
	Name       string          `json:"name"` // the base name shared by the archive and this note
	VM         string          `json:"vm"`
	Host       string          `json:"host"`
	Created    time.Time       `json:"created"`
	Manual     bool            `json:"manual"`
	Size       int64           `json:"size"`     // the archive
	Unpacked   int64           `json:"unpacked"` // the VM folder, as restore will need it on disk
	SHA256     string          `json:"sha256"`
	AppVersion string          `json:"app_version"`
	VMConfig   json.RawMessage `json:"vm_config,omitempty"` // vm.json at backup time
}

// BackupEntry is one row of a VM's backup list. Incomplete marks an
// archive without a note: a backup that never finished, never restorable.
type BackupEntry struct {
	BackupNote
	Incomplete bool   `json:"incomplete,omitempty"`
	Dir        string `json:"dir,omitempty"` // where FindBackups found it, below the folder it searched
}

const backupTimeLayout = "2006-01-02_150405"

var (
	backupBaseRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}_\d{4}-\d{2}-\d{2}_\d{6}$`)
	backupDirRe  = regexp.MustCompile(`^/[A-Za-z0-9._/ -]*$`)
)

func BackupBaseName(vmName string, t time.Time) string {
	return vmName + "_" + t.Format(backupTimeLayout)
}

// ValidateBackupName checks a backup's base name from a request: it
// becomes a file path inside the backup helpers' shell scripts (passed as
// a positional parameter, never spliced into the script text).
func ValidateBackupName(base string) error {
	if !backupBaseRe.MatchString(base) {
		return fmt.Errorf("invalid backup name %q", base)
	}
	return nil
}

// ValidateBackupDir checks a backup folder path before it becomes a bind
// mount source on a host.
func ValidateBackupDir(dir string) error {
	if !backupDirRe.MatchString(dir) || strings.Contains(dir, "..") || dir == "/" {
		return fmt.Errorf("backup folder must be an absolute path (letters, digits, . _ - / and spaces), not /")
	}
	return nil
}

// SetBackupFolder stores a node's backup folder: the local machine's in
// config.json, a remote host's in nodes.json. onRoot records whether it
// was on the system disk when set, so a share that is no longer mounted
// is noticed later; sameAsDisks keeps the warning about it visible.
func SetBackupFolder(configPath, vmsDir, nodeName, dir string, onRoot, sameAsDisks bool) error {
	if nodeName == "" || nodeName == LocalNodeName {
		cfg := rawConfig(configPath)
		cfg.BackupDir, cfg.BackupOnRoot, cfg.BackupSameAsDisks = dir, onRoot, sameAsDisks
		return SaveConfig(configPath, cfg)
	}
	nodes := LoadNodes(configPath, vmsDir)
	for i := range nodes {
		if nodes[i].Name == nodeName {
			nodes[i].BackupDir, nodes[i].BackupOnRoot, nodes[i].BackupSameAsDisks = dir, onRoot, sameAsDisks
			return SaveNodes(configPath, nodes)
		}
	}
	return fmt.Errorf("host %q not found", nodeName)
}

var ErrNoBackupFolder = errors.New("no backup folder is set for this host")

func notMounted(node Node) error {
	return fmt.Errorf("backup folder %s is on the system disk now, but was not when it was set: is the share or disk mounted?", node.BackupDir)
}

// BackupFolderWarnings are shown with the folder for as long as it is set;
// they never refuse it.
func BackupFolderWarnings(node Node) []string {
	switch {
	case node.BackupDir == "":
		return []string{}
	case node.BackupSameAsDisks:
		return []string{"This folder is on the same disk as the VM disks: if that disk fails, the VMs and their backups are lost together."}
	case node.BackupOnRoot:
		return []string{"This folder is on the host's system disk."}
	}
	return []string{}
}

// CheckBackupFolder runs before every backup and restore: the folder must
// still be writable, and a folder that was not on the system disk when it
// was set must not be on it now (an unmounted share leaves an empty
// directory on the system disk that a backup would fill).
func CheckBackupFolder(ctx context.Context, cli *client.Client, node Node) (docker.BackupFolderCheck, error) {
	if node.BackupDir == "" {
		return docker.BackupFolderCheck{}, ErrNoBackupFolder
	}
	check, err := docker.CheckBackupFolder(ctx, cli, node.BackupDir, node.DisksRoot)
	if err != nil {
		return check, err
	}
	if check.OnRoot && !node.BackupOnRoot {
		return check, notMounted(node)
	}
	return check, nil
}

// BackupVM writes one cold backup of a stopped VM. The caller makes sure
// it is stopped and stays stopped until this returns.
func BackupVM(ctx context.Context, cli *client.Client, node Node, name string, manual bool, appVersion string) (BackupNote, error) {
	vmJSON, err := newFileOps(ctx, cli, node, node.DisksRoot).ReadFile(name + "/vm.json")
	if err != nil {
		return BackupNote{}, fmt.Errorf("reading vm.json of %s: %w", name, err)
	}
	return BackupVMWithConfig(ctx, cli, node, name, vmJSON, manual, appVersion)
}

// BackupVMWithConfig is BackupVM for a caller that has already read the
// VM's vm.json (the backup helper reads it through the host's /).
func BackupVMWithConfig(ctx context.Context, cli *client.Client, node Node, name string, vmJSON []byte, manual bool, appVersion string) (BackupNote, error) {
	if !json.Valid(vmJSON) {
		return BackupNote{}, fmt.Errorf("vm.json of %s is not valid JSON", name)
	}
	if _, err := CheckBackupFolder(ctx, cli, node); err != nil {
		return BackupNote{}, err
	}
	diskDir, err := docker.DiskDir(ctx, cli, name)
	if err != nil || diskDir == "" {
		return BackupNote{}, fmt.Errorf("finding the folder of %s: %w", name, err)
	}
	now := time.Now()
	base := BackupBaseName(name, now)
	res, err := docker.BackupVMFolder(ctx, cli, diskDir, node.BackupDir, name, base)
	if err != nil {
		return BackupNote{}, err
	}
	note := BackupNote{
		Name: base, VM: name, Host: res.Host, Created: now, Manual: manual,
		Size: res.Size, Unpacked: res.Unpacked, SHA256: res.SHA256,
		AppVersion: appVersion, VMConfig: vmJSON,
	}
	data, err := json.Marshal(note)
	if err != nil {
		return BackupNote{}, fmt.Errorf("encoding backup note: %w", err)
	}
	if err := docker.WriteBackupNote(ctx, cli, node.BackupDir, res.Host, name, base, data); err != nil {
		return BackupNote{}, fmt.Errorf("writing backup note: %w", err)
	}
	return note, nil
}

// ListBackups returns this host's backups of a VM, newest first, and the
// host's folder name.
func ListBackups(ctx context.Context, cli *client.Client, node Node, name string) ([]BackupEntry, string, error) {
	if node.BackupDir == "" {
		return nil, "", ErrNoBackupFolder
	}
	files, err := docker.ListBackupFiles(ctx, cli, node.BackupDir, name)
	if err != nil {
		return nil, "", err
	}
	if files.OnRoot && !node.BackupOnRoot {
		return nil, "", notMounted(node)
	}
	return backupEntries(files, name), files.Host, nil
}

func backupEntries(files docker.BackupFiles, vmName string) []BackupEntry {
	entries := []BackupEntry{}
	noted := map[string]bool{}
	for _, line := range files.Notes {
		var n BackupNote
		if json.Unmarshal([]byte(line), &n) != nil || n.VM != vmName || ValidateBackupName(n.Name) != nil {
			continue
		}
		noted[n.Name] = true
		entries = append(entries, BackupEntry{BackupNote: n})
	}
	archives := map[string]bool{}
	for _, a := range files.Archives {
		archives[a] = true
		if !noted[a] && ValidateBackupName(a) == nil {
			entries = append(entries, BackupEntry{BackupNote: BackupNote{Name: a, VM: vmName, Host: files.Host}, Incomplete: true})
		}
	}
	kept := entries[:0]
	for _, e := range entries {
		if archives[e.Name] {
			kept = append(kept, e)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Name > kept[j].Name })
	return kept
}

func findBackup(ctx context.Context, cli *client.Client, node Node, name, base string) (BackupEntry, string, error) {
	entries, host, err := ListBackups(ctx, cli, node, name)
	if err != nil {
		return BackupEntry{}, "", err
	}
	for _, e := range entries {
		if e.Name == base {
			return e, host, nil
		}
	}
	return BackupEntry{}, "", fmt.Errorf("backup %s of %s not found", base, name)
}

// RestoreVM puts a stopped VM's folder back as it was in a backup. The
// caller recreates the container from the restored vm.json afterwards.
func RestoreVM(ctx context.Context, cli *client.Client, node Node, name, base string) error {
	if _, err := CheckBackupFolder(ctx, cli, node); err != nil {
		return err
	}
	e, host, err := findBackup(ctx, cli, node, name, base)
	if err != nil {
		return err
	}
	if e.Incomplete {
		return fmt.Errorf("backup %s never finished and can't be restored", base)
	}
	diskDir, err := docker.DiskDir(ctx, cli, name)
	if err != nil || diskDir == "" {
		return fmt.Errorf("finding the folder of %s: %w", name, err)
	}
	return docker.RestoreVMFolder(ctx, cli, diskDir, node.BackupDir, host, name, base, e.SHA256, e.Unpacked)
}

func DeleteBackup(ctx context.Context, cli *client.Client, node Node, name, base string) error {
	_, host, err := findBackup(ctx, cli, node, name, base)
	if err != nil {
		return err
	}
	return docker.DeleteBackup(ctx, cli, node.BackupDir, host, name, base)
}

var ErrBackupNotFound = errors.New("backup not found")

// DeleteBackupAt deletes a backup the Restore dialog lists: base in rel
// below dir ("" = node's backup folder), which needn't belong to a VM that
// still exists.
func DeleteBackupAt(ctx context.Context, cli *client.Client, node Node, dir, rel, base string) error {
	if dir == "" {
		dir = node.BackupDir
	}
	all, _, err := FindBackups(ctx, cli, node, dir)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(e BackupEntry) bool { return e.Dir == rel && e.Name == base }) {
		return fmt.Errorf("%w: %s in %s", ErrBackupNotFound, path.Join(rel, base), dir)
	}
	return docker.DeleteBackupAt(ctx, cli, dir, rel, base)
}

// RemoteBackupFolderSince is the first version whose binary has the
// backup-folder command. Older ones would take it for a plain start of
// the dashboard.
const RemoteBackupFolderSince = "v1.8.2"

var versionNumRe = regexp.MustCompile(`^v(\d+)\.(\d+)(?:\.(\d+))?`)

// VersionAtLeast compares "vX.Y.Z" versions, ignoring any "-N-gHASH"
// suffix. A version it can't read is never at least anything.
func VersionAtLeast(v, min string) bool {
	a, b := versionNumRe.FindStringSubmatch(v), versionNumRe.FindStringSubmatch(min)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return true
}

// SetRemoteBackupFolder writes the backup folder into the config.json of
// the GODockerHV installed on a remote host, through that host's own
// binary, so its own app and its scheduled backups use the same folder.
// dir is validated (ValidateBackupDir allows no quote) before it is put in
// single quotes in the shell command.
func SetRemoteBackupFolder(ctx context.Context, sshHost, password string, inst Install, dir string, onRoot, sameAsDisks bool) error {
	if err := ValidateBackupDir(dir); err != nil {
		return err
	}
	cmd := fmt.Sprintf("'%s/dockerhv' backup-folder --config '%s/config.json' --on-root=%t --same-as-disks=%t '%s'",
		inst.Dir, inst.Dir, onRoot, sameAsDisks, dir)
	if out, err := docker.RunSSHCommand(ctx, sshHost, password, cmd); err != nil {
		return fmt.Errorf("saving the backup folder on that host: %w %s", err, strings.TrimSpace(out))
	}
	return nil
}

// FindBackups lists the backups in dir, on node, and up to two folders
// below it, newest first, with node's own folder name. dir defaults to
// node's backup folder, which must still be mounted; another folder is
// only read. A backup's VM and host come from its note, its place (Dir)
// from where it was found.
func FindBackups(ctx context.Context, cli *client.Client, node Node, dir string) ([]BackupEntry, string, error) {
	if dir == "" {
		dir = node.BackupDir
	}
	if dir == "" {
		return nil, "", ErrNoBackupFolder
	}
	if err := ValidateBackupDir(dir); err != nil {
		return nil, "", err
	}
	files, err := docker.FindBackupFiles(ctx, cli, dir)
	if err != nil {
		return nil, "", err
	}
	if dir == node.BackupDir && files.OnRoot && !node.BackupOnRoot {
		return nil, "", notMounted(node)
	}
	return foundBackupEntries(files), files.Host, nil
}

var backupStampRe = regexp.MustCompile(`_\d{4}-\d{2}-\d{2}_\d{6}$`)

func foundBackupEntries(files docker.BackupFiles) []BackupEntry {
	split := func(p string) (string, string, bool) {
		dir, base := path.Split(p)
		dir = strings.TrimSuffix(dir, "/")
		if dir == "" {
			dir = "."
		}
		return dir, base, ValidateBackupPath(dir) == nil && ValidateBackupName(base) == nil
	}
	archives := map[string]bool{}
	for _, a := range files.Archives {
		if _, _, ok := split(a); ok {
			archives[a] = true
		}
	}
	all := []BackupEntry{}
	noted := map[string]bool{}
	for _, line := range files.Notes {
		p, data, _ := strings.Cut(line, " ")
		dir, base, ok := split(p)
		var n BackupNote
		if !ok || !archives[p] || json.Unmarshal([]byte(data), &n) != nil || n.Name != base || ValidateName(n.VM) != nil {
			continue
		}
		if ValidateBackupPath(n.Host) != nil || n.Host == "." {
			n.Host = ""
		}
		noted[p] = true
		all = append(all, BackupEntry{BackupNote: n, Dir: dir})
	}
	for a := range archives {
		if !noted[a] {
			dir, base, _ := split(a)
			all = append(all, BackupEntry{BackupNote: BackupNote{Name: base, VM: backupStampRe.ReplaceAllString(base, "")}, Dir: dir, Incomplete: true})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].Created.Equal(all[j].Created) {
			return all[i].Created.After(all[j].Created)
		}
		if all[i].Dir != all[j].Dir {
			return all[i].Dir < all[j].Dir
		}
		return all[i].Name > all[j].Name
	})
	return all
}

var backupPathPartRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// ValidateBackupPath checks where a backup lies below the folder it was
// found in ("." or one or two folder names), from a request: it becomes a
// path inside the backup helper's script (passed as a positional
// parameter).
func ValidateBackupPath(rel string) error {
	if rel == "." {
		return nil
	}
	parts := strings.Split(rel, "/")
	if len(parts) > 2 {
		return fmt.Errorf("invalid backup path %q", rel)
	}
	for _, p := range parts {
		if !backupPathPartRe.MatchString(p) || p == "." || p == ".." {
			return fmt.Errorf("invalid backup path %q", rel)
		}
	}
	return nil
}

// RestoreAs unpacks the backup base, found in rel below dir on node (dir
// "" is node's backup folder), as a new VM newName on node (newName may be
// the VM's own name), and returns its vm.json. Its identity (MAC, IP
// addresses, UUID) stays: the duplicate check keeps it from running next
// to the original. Only the name, the disk image names and what fix
// adapts to node change; autostart is off. vm.json is written before the
// caller creates the container, so a failed Create leaves a folder Recover
// can pick up.
func RestoreAs(ctx context.Context, cli *client.Client, node Node, dir, rel, base, newName string, fix func(*CreateRequest) error) (CreateRequest, error) {
	if dir == "" {
		dir = node.BackupDir
	}
	all, _, err := FindBackups(ctx, cli, node, dir)
	if err != nil {
		return CreateRequest{}, err
	}
	var e *BackupEntry
	for i := range all {
		if all[i].Dir == rel && all[i].Name == base {
			e = &all[i]
		}
	}
	if e == nil {
		return CreateRequest{}, fmt.Errorf("backup %s not found in %s", path.Join(rel, base), dir)
	}
	if e.Incomplete {
		return CreateRequest{}, fmt.Errorf("backup %s never finished and can't be restored", base)
	}
	if err := docker.RestoreVMFolderAs(ctx, cli, node.DisksRoot, dir, rel, e.VM, newName, base, e.SHA256, e.Unpacked); err != nil {
		return CreateRequest{}, err
	}
	req, err := LoadMeta(ctx, cli, node, newName)
	if err != nil {
		return CreateRequest{}, fmt.Errorf("reading the restored vm.json: %w", err)
	}
	req.Name, req.Node = newName, node.Name
	req.AutostartOrder, req.AutostartDelay = 0, 0
	if err := fix(&req); err != nil {
		return CreateRequest{}, fmt.Errorf("the files of %s are restored, but %w (Recover can retry)", newName, err)
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return CreateRequest{}, fmt.Errorf("marshaling vm.json: %w", err)
	}
	if err := newFileOps(ctx, cli, node, node.DisksRoot).WriteFile(newName+"/vm.json", data, 0o644); err != nil {
		return CreateRequest{}, fmt.Errorf("writing vm.json of %s: %w", newName, err)
	}
	return req, nil
}
