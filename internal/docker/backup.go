package docker

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
)

// Every backup helper runs on the host that holds the VM and the backup
// folder, so the same code serves the local machine and hosts reached over
// SSH, and archives never travel through this app.
const (
	backupMount   = "/backup"
	hostnameMount = "/host-hostname"
)

// The backup folder is mounted with a "bind" mount, not Binds: a missing
// source is then an error instead of a folder Docker quietly creates (as
// root) where an unmounted share should have been.
func backupFolderMount(dir string, readOnly bool) mount.Mount {
	return mount.Mount{Type: mount.TypeBind, Source: dir, Target: backupMount, ReadOnly: readOnly}
}

func hostnameFileMount() mount.Mount {
	return mount.Mount{Type: mount.TypeBind, Source: "/etc/hostname", Target: hostnameMount, ReadOnly: true}
}

// readHostname keeps only characters that are safe as a folder name; the
// result names the host's subfolder in the backup folder.
const readHostname = `host=$(tr -cd 'A-Za-z0-9._-' < ` + hostnameMount + `); [ -n "$host" ] || host=host`

var hostFolderRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// BackupFolderCheck is what CheckBackupFolder found out about a folder.
type BackupFolderCheck struct {
	Host        string // the host's own name, its subfolder in the backup folder
	Free        int64  // bytes free in the backup folder
	OnRoot      bool   // on the host's system disk
	SameAsDisks bool   // on the same disk as the VM disks
}

// CheckBackupFolder writes, reads back and deletes a test file in dir as
// the backup helper itself (root in a container), which is what an NFS
// share with root_squash refuses even when the app's own user can write.
func CheckBackupFolder(ctx context.Context, cli *client.Client, dir, disksRoot string) (BackupFolderCheck, error) {
	hc := &container.HostConfig{Mounts: []mount.Mount{
		backupFolderMount(dir, false),
		hostnameFileMount(),
		{Type: mount.TypeBind, Source: disksRoot, Target: "/disks", ReadOnly: true},
	}}
	script := `set -e
f=` + backupMount + `/.godockerhv-check-$$
echo godockerhv > "$f"
[ "$(cat "$f")" = godockerhv ] || { rm -f "$f"; echo "what was written could not be read back" >&2; exit 1; }
rm -f "$f"
` + readHostname + `
echo "$host"
stat -c %d ` + backupMount + ` ` + hostnameMount + ` /disks
df -B1 --output=avail ` + backupMount + ` | tail -n 1`
	out, err := runHelper(ctx, cli, hc, []string{"sh", "-c", script})
	if err != nil {
		switch msg := err.Error(); {
		case strings.Contains(msg, "bind source path does not exist"):
			return BackupFolderCheck{}, fmt.Errorf("backup folder %s does not exist on that host", dir)
		case strings.Contains(msg, "Permission denied"):
			return BackupFolderCheck{}, fmt.Errorf("backup folder %s can't be written: backups are written as root, and this folder refuses root. On an NFS share that is usually root_squash: export it with no_root_squash", dir)
		}
		return BackupFolderCheck{}, fmt.Errorf("backup folder %s can't be used: %w", dir, err)
	}
	return parseFolderCheck(out)
}

func parseFolderCheck(out string) (BackupFolderCheck, error) {
	f := strings.Fields(out)
	if len(f) != 5 || !hostFolderRe.MatchString(f[0]) {
		return BackupFolderCheck{}, fmt.Errorf("unexpected backup folder check output %q", out)
	}
	free, err := strconv.ParseInt(f[4], 10, 64)
	if err != nil {
		return BackupFolderCheck{}, fmt.Errorf("unexpected free space %q", f[4])
	}
	return BackupFolderCheck{Host: f[0], Free: free, OnRoot: f[1] == f[2], SameAsDisks: f[1] == f[3]}, nil
}

// BackupResult describes an archive BackupVMFolder wrote.
type BackupResult struct {
	Host     string
	SHA256   string
	Size     int64 // the archive
	Unpacked int64 // the VM folder it holds
}

// BackupVMFolder packs the VM folder diskDir into
// <dir>/<host>/<name>/<base>.tar.zst. The archive is written as .partial
// and renamed only when complete, so an interrupted backup never looks
// like a finished one. name and base must be validated by the caller: they
// become paths inside the helper.
func BackupVMFolder(ctx context.Context, cli *client.Client, diskDir, dir, name, base string) (BackupResult, error) {
	hc := &container.HostConfig{Mounts: []mount.Mount{
		backupFolderMount(dir, false),
		hostnameFileMount(),
		{Type: mount.TypeBind, Source: diskDir, Target: "/src/" + name, ReadOnly: true},
	}}
	script := `set -eo pipefail
command -v zstd >/dev/null || { echo "the debian13-hypervisor image has no zstd: rebuild the image" >&2; exit 1; }
umask 077
` + readHostname + `
d="` + backupMount + `/$host/$1"
mkdir -p "$d"
f="$d/$2.tar.zst"
trap 'rm -f "$f.partial"' EXIT
unpacked=$(du -sb "/src/$1" | cut -f1)
sum=$(tar -C /src --warning=no-file-ignored -cf - "$1" | zstd -T0 -q -c | tee "$f.partial" | sha256sum | cut -d' ' -f1)
mv "$f.partial" "$f"
trap - EXIT
echo "$host $sum $(stat -c %s "$f") $unpacked"`
	out, err := runJobHelper(ctx, cli, name, hc, []string{"bash", "-c", script, "bash", name, base})
	if err != nil {
		return BackupResult{}, fmt.Errorf("backing up %s: %w", name, err)
	}
	return parseBackupResult(out)
}

func parseBackupResult(out string) (BackupResult, error) {
	f := strings.Fields(out)
	if len(f) != 4 || !hostFolderRe.MatchString(f[0]) {
		return BackupResult{}, fmt.Errorf("unexpected backup output %q", out)
	}
	size, err1 := strconv.ParseInt(f[2], 10, 64)
	unpacked, err2 := strconv.ParseInt(f[3], 10, 64)
	if err1 != nil || err2 != nil {
		return BackupResult{}, fmt.Errorf("unexpected backup output %q", out)
	}
	return BackupResult{Host: f[0], SHA256: f[1], Size: size, Unpacked: unpacked}, nil
}

// BackupFiles is what one VM's folder in the backup folder holds: the
// notes (one JSON line each) and the base names of finished archives.
// OnRoot reports whether the backup folder is on the host's system disk.
type BackupFiles struct {
	Host     string
	OnRoot   bool
	Notes    []string
	Archives []string
}

// ListBackupFiles reads <dir>/<this host>/<name>/.
func ListBackupFiles(ctx context.Context, cli *client.Client, dir, name string) (BackupFiles, error) {
	hc := &container.HostConfig{Mounts: []mount.Mount{backupFolderMount(dir, true), hostnameFileMount()}}
	script := readHostname + `
echo "H $host"
echo "D $(stat -c %d ` + backupMount + ` ` + hostnameMount + `)"
cd "` + backupMount + `/$host/$1" 2>/dev/null || exit 0
for f in *.tar.zst; do [ -e "$f" ] && echo "A ${f%.tar.zst}"; done
for f in *.json; do [ -e "$f" ] && { printf 'N '; tr -d '\n' < "$f"; echo; }; done
exit 0`
	out, err := runHelper(ctx, cli, hc, []string{"sh", "-c", script, "sh", name})
	if err != nil {
		return BackupFiles{}, fmt.Errorf("listing backups of %s: %w", name, err)
	}
	return parseBackupFiles(out), nil
}

func parseBackupFiles(out string) BackupFiles {
	var bf BackupFiles
	for _, line := range strings.Split(out, "\n") {
		kind, rest, ok := strings.Cut(line, " ")
		if !ok || rest == "" {
			continue
		}
		switch kind {
		case "H":
			bf.Host = rest
		case "D":
			devs := strings.Fields(rest)
			bf.OnRoot = len(devs) == 2 && devs[0] == devs[1]
		case "A":
			bf.Archives = append(bf.Archives, rest)
		case "N":
			bf.Notes = append(bf.Notes, rest)
		}
	}
	return bf
}

// WriteBackupNote writes a backup's note next to its archive, last, so a
// backup exists only once its note does.
func WriteBackupNote(ctx context.Context, cli *client.Client, dir, host, name, base string, note []byte) error {
	return RemoteWriteFile(ctx, cli, dir, path.Join(host, name, base+".json"), note, 0o600)
}

// DeleteBackup removes one backup's archive and note.
func DeleteBackup(ctx context.Context, cli *client.Client, dir, host, name, base string) error {
	return DeleteBackupAt(ctx, cli, dir, path.Join(host, name), base)
}

// DeleteBackupAt removes the backup base lying in rel below dir: its
// archive, note and a never-finished archive.
func DeleteBackupAt(ctx context.Context, cli *client.Client, dir, rel, base string) error {
	d := remoteHelperMount + "/" + rel
	_, err := runHelperArgv(ctx, cli, dir, []string{"rm", "-f", d + "/" + base + ".tar.zst", d + "/" + base + ".json", d + "/" + base + ".tar.zst.partial"})
	if err != nil {
		return fmt.Errorf("deleting backup %s: %w", path.Join(rel, base), err)
	}
	return nil
}

// RestoreVMFolder replaces the VM folder diskDir with the one in a backup
// archive. The archive's checksum and the free space are checked first, it
// is unpacked next to diskDir, and only a complete copy takes diskDir's
// place, so a failure anywhere leaves the VM as it was. The swap is one
// atomic rename (RENAME_EXCHANGE), so there is never a moment without a
// VM folder: Docker would make an empty one for a VM started then, and
// it would boot a new blank disk. Where the filesystem can't exchange
// (NFS) it is two renames, and a restore stopped between them is undone
// by the next one. Our own archives
// hold only plain files and folders; anything else (a link such as
// vnc.pwd -> /etc/shadow, a device node) comes from an archive planted in a
// shared backup folder and would later be read as root, so it is refused.
// So is a setuid/setgid file: tar runs as root and keeps owner and mode, so
// it would land in the disks folder as a setuid-root program.
func RestoreVMFolder(ctx context.Context, cli *client.Client, diskDir, dir, host, name, base, sha256 string, unpacked int64) error {
	hc := &container.HostConfig{Mounts: []mount.Mount{
		backupFolderMount(dir, true),
		{Type: mount.TypeBind, Source: path.Dir(diskDir), Target: "/disks"},
	}}
	script := `set -eo pipefail
command -v zstd >/dev/null || { echo "the debian13-hypervisor image has no zstd: rebuild the image" >&2; exit 1; }
a="` + backupMount + `/$1/$2/$3.tar.zst"
echo "$4  $a" | sha256sum -c --status || { echo "the archive is damaged (checksum does not match), nothing was changed" >&2; exit 1; }
avail=$(df -B1 --output=avail /disks | tail -n 1)
[ "$avail" -gt "$5" ] || { echo "not enough free space: the VM folder needs $5 bytes, $avail are free" >&2; exit 1; }
t="/disks/.godockerhv-restore-$6"
o="/disks/.godockerhv-old-$6"
if [ -d "$o" ] && [ ! -e "/disks/$6" ]; then mv "$o" "/disks/$6"; fi
rm -rf "$t" "$o"
mkdir -m 700 "$t"
trap 'rm -rf "$t"' EXIT
zstd -dc "$a" | tar -C "$t" -xpf -
odd=$(find "$t" \( \( ! -type f ! -type d \) -o \( -type f -perm /6000 \) \) -print -quit)
[ -z "$odd" ] || { echo "the archive holds something that is not a plain file or folder, or a setuid/setgid file (${odd#"$t/"}), nothing was changed" >&2; exit 1; }
[ -f "$t/$2/vm.json" ] || { echo "the archive holds no $2/vm.json, nothing was changed" >&2; exit 1; }
if [ ! -e "/disks/$6" ]; then
  mv "$t/$2" "/disks/$6"
elif ! mv -T --exchange "$t/$2" "/disks/$6" 2>/dev/null; then
  mv "/disks/$6" "$o"
  mv "$t/$2" "/disks/$6" || { mv "$o" "/disks/$6"; exit 1; }
  rm -rf "$o"
fi`
	_, err := runJobHelper(ctx, cli, name, hc, []string{"bash", "-c", script, "bash",
		host, name, base, sha256, strconv.FormatInt(unpacked, 10), path.Base(diskDir)})
	if err != nil {
		return fmt.Errorf("restoring %s from %s: %w", name, base, err)
	}
	return nil
}

// FindBackupFiles looks for backups in dir and up to two folders below
// it: a backup folder (<host>/<vm>/), one VM's folder, or archives copied
// by hand. Notes and archives carry their path relative to dir.
func FindBackupFiles(ctx context.Context, cli *client.Client, dir string) (BackupFiles, error) {
	hc := &container.HostConfig{Mounts: []mount.Mount{backupFolderMount(dir, true), hostnameFileMount()}}
	script := readHostname + `
echo "H $host"
echo "D $(stat -c %d ` + backupMount + ` ` + hostnameMount + `)"
cd ` + backupMount + `
find . -mindepth 1 -maxdepth 3 -type f \( -name '*.tar.zst' -o -name '*.json' \) | while IFS= read -r f; do
  f=${f#./}
  case "$f" in
    *.tar.zst) echo "A ${f%.tar.zst}" ;;
    *.json) printf 'N %s ' "${f%.json}"; tr -d '\n' < "$f"; echo ;;
  esac
done
exit 0`
	out, err := runHelper(ctx, cli, hc, []string{"sh", "-c", script})
	if err != nil {
		if strings.Contains(err.Error(), "bind source path does not exist") {
			return BackupFiles{}, fmt.Errorf("folder %s does not exist on that host", dir)
		}
		return BackupFiles{}, fmt.Errorf("looking for backups in %s: %w", dir, err)
	}
	return parseBackupFiles(out), nil
}

// RestoreVMFolderAs unpacks the backup base of name, in rel below dir, as
// a new VM folder newName in disksRoot. Only the disk images that start.sh
// opens by the VM's name (name.qcow2, name-dataN.qcow2) are renamed;
// everything else, vm.json included, is as in the backup, and the caller
// rewrites vm.json. The files get the owner of disksRoot: the backup's
// owner is the other host's user id, and this host's app reads vm.json and
// vnc.pwd as its own user. An existing folder is never touched.
func RestoreVMFolderAs(ctx context.Context, cli *client.Client, disksRoot, dir, rel, name, newName, base, sha256 string, unpacked int64) error {
	hc := &container.HostConfig{Mounts: []mount.Mount{
		backupFolderMount(dir, true),
		{Type: mount.TypeBind, Source: disksRoot, Target: "/disks"},
	}}
	script := `set -eo pipefail
command -v zstd >/dev/null || { echo "the debian13-hypervisor image has no zstd: rebuild the image" >&2; exit 1; }
a="` + backupMount + `/$1/$3.tar.zst"
d="/disks/$6"
[ ! -e "$d" ] || { echo "a folder $6 already exists in the disks folder of this host, nothing was changed" >&2; exit 1; }
echo "$4  $a" | sha256sum -c --status || { echo "the archive is damaged (checksum does not match), nothing was changed" >&2; exit 1; }
avail=$(df -B1 --output=avail /disks | tail -n 1)
[ "$avail" -gt "$5" ] || { echo "not enough free space: the VM folder needs $5 bytes, $avail are free" >&2; exit 1; }
t="/disks/.godockerhv-restore-$6"
rm -rf "$t"
mkdir -m 700 "$t"
trap 'rm -rf "$t"' EXIT
zstd -dc "$a" | tar -C "$t" -xpf -
odd=$(find "$t" \( \( ! -type f ! -type d \) -o \( -type f -perm /6000 \) \) -print -quit)
[ -z "$odd" ] || { echo "the archive holds something that is not a plain file or folder, or a setuid/setgid file (${odd#"$t/"}), nothing was changed" >&2; exit 1; }
[ -f "$t/$2/vm.json" ] || { echo "the archive holds no $2/vm.json, nothing was changed" >&2; exit 1; }
chown -R --reference=/disks "$t/$2"
if [ "$2" != "$6" ]; then
  cd "$t/$2"
  for f in "$2".qcow2 "$2"-data*.qcow2; do
    if [ -e "$f" ]; then mv "$f" "$6${f#"$2"}"; fi
  done
  cd /
fi
mv "$t/$2" "$d"`
	_, err := runJobHelper(ctx, cli, newName, hc, []string{"bash", "-c", script, "bash",
		rel, name, base, sha256, strconv.FormatInt(unpacked, 10), newName})
	if err != nil {
		return fmt.Errorf("restoring %s from %s as %s: %w", name, base, newName, err)
	}
	return nil
}
