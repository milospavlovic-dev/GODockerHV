package vm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadNodesSynthesizesLocal(t *testing.T) {
	dir := t.TempDir()
	disksRoot := filepath.Join(dir, "disks")
	isoRepo := filepath.Join(dir, "isos")
	for _, d := range []string{disksRoot, isoRepo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{DisksRoot: disksRoot, ISORepo: isoRepo}
	data, _ := json.Marshal(cfg)
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	vmsDir := filepath.Join(dir, "vms")

	nodes := LoadNodes(configPath, vmsDir)
	if len(nodes) != 1 {
		t.Fatalf("len(nodes) = %d, want 1 (just the synthesized local node)", len(nodes))
	}
	local := nodes[0]
	if local.Name != LocalNodeName || !local.Builtin || !local.IsLocal() {
		t.Errorf("local node = %+v, want Name=%q Builtin=true IsLocal()=true", local, LocalNodeName)
	}
	if local.DisksRoot != disksRoot || local.ISORepo != isoRepo || local.VMsDir != vmsDir {
		t.Errorf("local node paths = %+v, want disks_root=%q iso_repo=%q vms_dir=%q", local, disksRoot, isoRepo, vmsDir)
	}
}

func TestSaveNodesRoundTripsOnlyCustomNodes(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")

	custom := Node{Name: "labserver", SSHHost: "user@labserver", Password: "s3cret", DisksRoot: "/data/disks", ISORepo: "/data/isos", VMsDir: "/data/vms"}
	local := Node{Name: LocalNodeName, Builtin: true}
	if err := SaveNodes(configPath, []Node{local, custom}); err != nil {
		t.Fatalf("SaveNodes() error: %v", err)
	}

	nodes := LoadNodes(configPath, "/whatever/vms")
	if len(nodes) != 2 {
		t.Fatalf("len(nodes) = %d, want 2 (synthesized local + 1 custom)", len(nodes))
	}
	if nodes[0].Name != LocalNodeName || !nodes[0].Builtin {
		t.Errorf("nodes[0] = %+v, want the synthesized local node first", nodes[0])
	}
	if nodes[1].Name != "labserver" || nodes[1].SSHHost != "user@labserver" || nodes[1].IsLocal() {
		t.Errorf("nodes[1] = %+v, want the persisted custom node unchanged", nodes[1])
	}
	if nodes[1].Password != "s3cret" {
		t.Errorf("nodes[1].Password = %q, want it to round-trip through nodes.json (sanitizing it for HTTP responses is the web layer's job, not storage's)", nodes[1].Password)
	}

	raw, err := os.ReadFile(NodesPath(configPath))
	if err != nil {
		t.Fatalf("reading nodes.json: %v", err)
	}
	var stored []Node
	json.Unmarshal(raw, &stored)
	if len(stored) != 1 {
		t.Errorf("nodes.json has %d entries, want 1 (the builtin local node must never round-trip)", len(stored))
	}
}

func TestSaveNodesKeepsPasswordsOwnerOnly(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	path := NodesPath(configPath)
	if err := os.WriteFile(path, []byte("[]"), 0o644); err != nil {
		t.Fatalf("seeding old world-readable nodes.json: %v", err)
	}

	nodes := []Node{{Name: "lab", SSHHost: "user@lab", Password: "secret"}}
	if err := SaveNodes(configPath, nodes); err != nil {
		t.Fatalf("SaveNodes() error: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat nodes.json: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("nodes.json mode = %o, want 600", mode)
	}
}

func TestLoadNodesPutsRemoteBookkeepingUnderDisksUnlessChosen(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	stored := []Node{
		{Name: "new", SSHHost: "u@new", DisksRoot: "/srv/vms"},
		{Name: "old", SSHHost: "u@old", DisksRoot: "/srv/vms", VMsDir: "/srv/bookkeeping"},
	}
	data, _ := json.Marshal(stored)
	if err := os.WriteFile(NodesPath(configPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, n := range LoadNodes(configPath, filepath.Join(dir, "vms")) {
		got[n.Name] = n.VMsDir
	}
	if got["new"] != "/srv/vms/"+RemoteVMsSubdir {
		t.Errorf("node without vms_dir: VMsDir = %q, want under its disks folder", got["new"])
	}
	if got["old"] != "/srv/bookkeeping" {
		t.Errorf("node with its own vms_dir: VMsDir = %q, want it kept", got["old"])
	}
}

func TestParseInstallUsesTheHostsOwnFolders(t *testing.T) {
	out := "/home/admin/GODockerHV\n{\n  \"disks_root\": \"/home/admin/DockerVMs\",\n  \"iso_repo\": \"/mnt/iso\",\n  \"backup_dir\": \"/mnt/backup\"\n}\n"
	inst, ok := parseInstall(out)
	if !ok {
		t.Fatalf("parseInstall rejected a normal install")
	}
	if inst.DisksRoot != "/home/admin/DockerVMs" || inst.ISORepo != "/mnt/iso" || inst.VMsDir != "/home/admin/GODockerHV/vms" ||
		inst.Dir != "/home/admin/GODockerHV" || inst.BackupDir != "/mnt/backup" {
		t.Errorf("got %+v", inst)
	}
}

func TestParseInstallRejectsOddPaths(t *testing.T) {
	for _, out := range []string{
		"",
		"/opt/GODockerHV\nnot json",
		"/opt/GODockerHV\n{\"disks_root\": \"relative/disks\", \"iso_repo\": \"/isos\"}",
		"/opt/GODockerHV\n{\"disks_root\": \"/disks; rm -rf /\", \"iso_repo\": \"/isos\"}",
		"/opt/GODockerHV\n{\"disks_root\": \"/disks/../etc\", \"iso_repo\": \"/isos\"}",
		"/opt/GODockerHV\n{\"disks_root\": \"\", \"iso_repo\": \"/isos\"}",
	} {
		if _, ok := parseInstall(out); ok {
			t.Errorf("parseInstall accepted %q", out)
		}
	}
}

func TestDamagedSettingsStopAChange(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	damaged := []byte(`[{"name":"lab","ssh_ho`)
	for _, path := range []string{configPath, NodesPath(configPath)} {
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add := func(nodes []Node) ([]Node, error) { return append(nodes, Node{Name: "new"}), nil }
	if err := UpdateNodes(configPath, add); err == nil {
		t.Errorf("a damaged nodes.json was changed")
	}
	if err := SetBackupSchedule(configPath, "", LocalNodeName, nil); err == nil {
		t.Errorf("a damaged config.json was changed")
	}
	for _, path := range []string{configPath, NodesPath(configPath)} {
		if got, _ := os.ReadFile(path); string(got) != string(damaged) {
			t.Errorf("%s was overwritten: %s", path, got)
		}
	}
}
