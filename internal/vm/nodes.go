package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"dockerhv/internal/atomicfile"
	"dockerhv/internal/docker"
)

// LocalNodeName is the built-in entry representing the machine dockerhv
// itself runs on — synthesized fresh by LoadNodes on every call from the
// existing config.json/vmsDir, never read back from nodes.json, same
// pattern as Network's "Docker" builtin in networks.go.
const LocalNodeName = "This machine"

// Node is a Docker daemon GODockerHV can manage VMs on: either the local
// machine (the LocalNodeName builtin), or a remote host reached over SSH
// (see internal/docker.ClientManager) — the same mechanism `docker -H
// ssh://...`/`docker context` use, so a remote host needs only SSH and
// Docker, not this app's own dashboard running there.
//
// DisksRoot/ISORepo/VMsDir are paths as seen by THAT node's own Docker
// daemon and filesystem — never the machine dockerhv's own process runs
// on for a non-local node, since Docker bind-mounts are resolved by the
// daemon, not the API client.
type Node struct {
	Name              string          `json:"name"`
	SSHHost           string          `json:"ssh_host"`           // e.g. "user@labserver.local"; empty for the local builtin
	Password          string          `json:"password,omitempty"` // password-based SSH auth (see internal/docker/sshpassword.go) — an explicitly lower-security fallback for hosts with no key-based auth set up. Round-trips through nodes.json (SaveNodes/LoadNodes use this same struct) but handleListNodes MUST zero it before ever encoding a Node for an HTTP response — never send it back to the browser.
	DisksRoot         string          `json:"disks_root"`
	ISORepo           string          `json:"iso_repo"`
	VMsDir            string          `json:"vms_dir"`
	BackupDir         string          `json:"backup_dir,omitempty"`
	BackupOnRoot      bool            `json:"backup_on_root,omitempty"`
	BackupSameAsDisks bool            `json:"backup_same_as_disks,omitempty"`
	BackupSchedule    *BackupSchedule `json:"backup_schedule,omitempty"`
	StacksDir         string          `json:"stacks_dir,omitempty"`
	Builtin           bool            `json:"-"`
}

// IsLocal reports whether this node is the machine dockerhv's own process
// runs on (the local Docker socket), as opposed to a remote host reached
// over SSH.
func (n Node) IsLocal() bool {
	return n.SSHHost == ""
}

// NodesPath returns the path to nodes.json, a sibling of config.json.
func NodesPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "nodes.json")
}

// LoadNodes reads nodes.json for user-added remote hosts, then always
// prepends a synthesized LocalNodeName builtin built from the existing
// config.json/vmsDir — exactly the values every install already has,
// so existing installs need no migration at all: the local node is just a
// view over data that already exists, never persisted to nodes.json itself.
func LoadNodes(configPath, vmsDir string) []Node {
	cfg := LoadConfig(configPath)
	nodes := []Node{{
		Name:              LocalNodeName,
		Builtin:           true,
		DisksRoot:         cfg.DisksRoot,
		ISORepo:           cfg.ISORepo,
		VMsDir:            vmsDir,
		BackupDir:         cfg.BackupDir,
		BackupOnRoot:      cfg.BackupOnRoot,
		BackupSameAsDisks: cfg.BackupSameAsDisks,
		BackupSchedule:    cfg.BackupSchedule,
		StacksDir:         cfg.StacksDir,
	}}

	var stored []Node
	if data, err := os.ReadFile(NodesPath(configPath)); err == nil {
		json.Unmarshal(data, &stored)
	}
	for _, n := range stored {
		if n.Builtin {
			continue
		}
		if n.VMsDir == "" && n.DisksRoot != "" {
			n.VMsDir = path.Join(n.DisksRoot, RemoteVMsSubdir)
		}
		nodes = append(nodes, n)
	}
	return nodes
}

// RemoteVMsSubdir is where a remote node keeps its VMs' start.sh/qmp.sock
// folders when nobody chose a place: under its disks folder, so the user
// only ever picks disks and ISOs. Dot-named, and without a vm.json, so
// the orphan scan of the disks folder never takes it for a VM. A node
// saved with its own vms_dir keeps it (its containers bind-mount it).
const RemoteVMsSubdir = ".godockerhv-vms"

// SaveNodes persists only genuinely remote (non-builtin) nodes — the local
// node is synthesized fresh by LoadNodes and must never round-trip through
// the file.
func SaveNodes(configPath string, nodes []Node) error {
	custom := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		if !n.Builtin {
			custom = append(custom, n)
		}
	}
	data, err := json.MarshalIndent(custom, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(NodesPath(configPath), data, 0o600)
}

// UpdateNodes changes the remote hosts of nodes.json. Like UpdateConfig it
// refuses a file that does not parse, which would lose the other hosts.
func UpdateNodes(configPath string, fn func([]Node) ([]Node, error)) error {
	path := NodesPath(configPath)
	return atomicfile.Locked(path, func() error {
		var nodes []Node
		if err := readStrict(path, &nodes); err != nil {
			return err
		}
		nodes, err := fn(nodes)
		if err != nil {
			return err
		}
		return SaveNodes(configPath, nodes)
	})
}

// UpdateNode changes one remote host in nodes.json.
func UpdateNode(configPath, name string, fn func(*Node)) error {
	return UpdateNodes(configPath, func(nodes []Node) ([]Node, error) {
		for i := range nodes {
			if nodes[i].Name == name {
				fn(&nodes[i])
				return nodes, nil
			}
		}
		return nil, fmt.Errorf("host %q not found", name)
	})
}

// discoverInstallCmd prints the folder of a GODockerHV already installed on
// a host (the systemd service's, else ~/GODockerHV) followed by its
// config.json, and fails when there is none.
const discoverInstallCmd = `d=$(systemctl show -p ExecStart --value godockerhv 2>/dev/null | sed -n 's/.*path=\([^ ;]*\).*/\1/p'); d=${d%/dockerhv}; [ -n "$d" ] || d=$HOME/GODockerHV; [ -f "$d/config.json" ] && printf '%s\n' "$d" && cat "$d/config.json"`

// InInstall runs script on a remote host only when GODockerHV is installed
// there, with that install's folder in $d; it prints nothing otherwise.
func InInstall(script string) string {
	return "{ " + discoverInstallCmd + "; } >/dev/null && " + script
}

// installPathRe limits what a remote host's own files may hand us: these
// paths become bind-mount sources and folders the app creates and deletes
// in on that host.
var installPathRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

// Install is a GODockerHV found on a remote host: its folder and the
// folders its own config.json names.
type Install struct {
	Dir               string
	DisksRoot         string
	ISORepo           string
	VMsDir            string
	BackupDir         string
	BackupOnRoot      bool
	BackupSameAsDisks bool
	BackupSchedule    *BackupSchedule
	StacksDir         string
}

// DiscoverInstall finds a GODockerHV already running on a remote host and
// returns its disks, ISO, per-VM and backup folders, so a desktop app that
// adds the host works on the same VMs and files as that host's own app
// instead of keeping a second set of start.sh/vm.json files beside them.
func DiscoverInstall(ctx context.Context, sshHost, password string) (Install, bool) {
	out, err := docker.RunSSHCommand(ctx, sshHost, password, discoverInstallCmd)
	if err != nil {
		return Install{}, false
	}
	return parseInstall(out)
}

// DiscoverBinary returns the dockerhv binary of the GODockerHV installed on
// a remote host. The path is allow-listed (installPathRe), so it may be
// spliced into a shell command on that host.
func DiscoverBinary(ctx context.Context, sshHost, password string) (string, bool) {
	inst, ok := DiscoverInstall(ctx, sshHost, password)
	if !ok {
		return "", false
	}
	return path.Join(inst.Dir, "dockerhv"), true
}

var versionRe = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

// RemoteApp is the GODockerHV installed on a remote host. Port is its
// service's HTTPS port, 0 when it doesn't run as a service.
type RemoteApp struct {
	Version string
	Port    int
}

// remoteAppCmd prints the version, then "service <port>" when the
// godockerhv unit is running (7070 when its command line names no port).
const remoteAppCmd = `"$d/dockerhv" -version; if systemctl is-active -q godockerhv 2>/dev/null; then p=$(systemctl show -p ExecStart --value godockerhv | sed -n 's/.*argv\[\]=[^;]*--port[ =]\([0-9]*\).*/\1/p'); echo "service ${p:-7070}"; fi`

// DiscoverApp returns the GODockerHV installed on a remote host, a zero
// RemoteApp when there is none or it prints something unexpected. err is
// set only when the host couldn't be asked.
func DiscoverApp(ctx context.Context, sshHost, password string) (RemoteApp, error) {
	out, err := docker.RunSSHCommand(ctx, sshHost, password, InInstall(remoteAppCmd)+" || true")
	if err != nil {
		return RemoteApp{}, err
	}
	return parseRemoteApp(out), nil
}

func parseRemoteApp(out string) RemoteApp {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	v := strings.TrimSpace(lines[0])
	if !versionRe.MatchString(v) {
		return RemoteApp{}
	}
	app := RemoteApp{Version: v}
	if len(lines) > 1 {
		if p, ok := strings.CutPrefix(strings.TrimSpace(lines[1]), "service "); ok {
			if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
				app.Port = n
			}
		}
	}
	return app
}

// DiscoverVersion returns the version of the GODockerHV installed on a
// remote host, "" when there is none.
func DiscoverVersion(ctx context.Context, sshHost, password string) (string, error) {
	app, err := DiscoverApp(ctx, sshHost, password)
	return app.Version, err
}

func parseInstall(out string) (Install, bool) {
	dir, rest, found := strings.Cut(out, "\n")
	if !found {
		return Install{}, false
	}
	var cfg Config
	if err := json.Unmarshal([]byte(rest), &cfg); err != nil {
		return Install{}, false
	}
	dir = strings.TrimSpace(dir)
	inst := Install{Dir: dir, DisksRoot: cfg.DisksRoot, ISORepo: cfg.ISORepo, VMsDir: path.Join(dir, "vms")}
	for _, p := range []string{inst.Dir, inst.DisksRoot, inst.ISORepo, inst.VMsDir} {
		if !installPathRe.MatchString(p) || strings.Contains(p, "..") {
			return Install{}, false
		}
	}
	if cfg.BackupDir != "" && ValidateBackupDir(cfg.BackupDir) == nil {
		inst.BackupDir, inst.BackupOnRoot, inst.BackupSameAsDisks = cfg.BackupDir, cfg.BackupOnRoot, cfg.BackupSameAsDisks
	}
	if cfg.StacksDir != "" && ValidateStacksDir(cfg.StacksDir) == nil {
		inst.StacksDir = cfg.StacksDir
	}
	if cfg.BackupSchedule != nil && ValidateBackupSchedule(*cfg.BackupSchedule) == nil {
		inst.BackupSchedule = cfg.BackupSchedule
	}
	return inst, true
}
