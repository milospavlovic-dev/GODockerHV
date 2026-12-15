package vm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dockerhv/internal/docker"
)

func TestBackupEntriesNeedArchiveAndMarkUnfinished(t *testing.T) {
	note := func(name string) string {
		b, _ := json.Marshal(BackupNote{Name: name, VM: "DEB01", SHA256: "x"})
		return string(b)
	}
	files := docker.BackupFiles{
		Host: "labserver",
		Notes: []string{
			note("DEB01_2026-12-05_020000"),
			note("DEB01_2026-12-06_020000"),
			note("DEB01_2026-12-01_020000"), // its archive is gone
			"not json",
		},
		Archives: []string{"DEB01_2026-12-05_020000", "DEB01_2026-12-06_020000", "DEB01_2026-12-07_020000"},
	}
	got := backupEntries(files, "DEB01")
	var names []string
	for _, e := range got {
		names = append(names, fmt.Sprintf("%s:%v", e.Name, e.Incomplete))
	}
	want := "[DEB01_2026-12-07_020000:true DEB01_2026-12-06_020000:false DEB01_2026-12-05_020000:false]"
	if fmt.Sprint(names) != want {
		t.Errorf("entries = %v, want %v", names, want)
	}
}

func TestValidateBackupNameRejectsPaths(t *testing.T) {
	for _, vmName := range []string{"DEB01", "web.01"} {
		if err := ValidateBackupName(BackupBaseName(vmName, time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC))); err != nil {
			t.Errorf("own name of %s refused: %v", vmName, err)
		}
	}
	for _, bad := range []string{"../x_2026-12-06_020000", ".x_2026-12-06_020000", "DEB01", "DEB01_2026-12-06_020000/../..", "a b_2026-12-06_020000"} {
		if ValidateBackupName(bad) == nil {
			t.Errorf("ValidateBackupName(%q) accepted", bad)
		}
	}
}

func TestValidateBackupDir(t *testing.T) {
	for _, ok := range []string{"/mnt/backup", "/srv/VM Backups"} {
		if err := ValidateBackupDir(ok); err != nil {
			t.Errorf("ValidateBackupDir(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"relative", "/", "/a/../etc", "/a:b", "/a;rm"} {
		if ValidateBackupDir(bad) == nil {
			t.Errorf("ValidateBackupDir(%q) accepted", bad)
		}
	}
}

func TestSetBackupFolderKeepsLocalConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := SaveConfig(cfgPath, Config{DisksRoot: "/gone/disks", ISORepo: "/gone/iso"}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := SetBackupFolder(cfgPath, dir, LocalNodeName, "/mnt/backup", false, false); err != nil {
		t.Fatalf("SetBackupFolder: %v", err)
	}
	data, _ := os.ReadFile(cfgPath)
	var cfg Config
	json.Unmarshal(data, &cfg)
	if cfg.DisksRoot != "/gone/disks" || cfg.ISORepo != "/gone/iso" || cfg.BackupDir != "/mnt/backup" {
		t.Errorf("config after SetBackupFolder = %+v", cfg)
	}
}

func TestVersionAtLeastIgnoresBuildSuffix(t *testing.T) {
	for _, c := range []struct {
		v, min string
		want   bool
	}{
		{"v1.8.2", "v1.8.2", true},
		{"v1.8.2-3-gabc123", "v1.8.2", true},
		{"v1.8.1-9-gabc123", "v1.8.2", false},
		{"v1.10.0", "v1.8.2", true},
		{"v2.0", "v1.8.2", true},
		{"", "v1.8.2", false},
		{"dev", "v1.8.2", false},
	} {
		if got := VersionAtLeast(c.v, c.min); got != c.want {
			t.Errorf("VersionAtLeast(%q, %q) = %v, want %v", c.v, c.min, got, c.want)
		}
	}
}

func TestPruneKeepsNewestScheduledAndNeverManual(t *testing.T) {
	e := func(name string, manual, incomplete bool) BackupEntry {
		return BackupEntry{BackupNote: BackupNote{Name: name, Manual: manual}, Incomplete: incomplete}
	}
	entries := []BackupEntry{ // newest first, as ListBackups returns them
		e("DEB01_2026-12-06_020000", false, false),
		e("DEB01_2026-12-05_120000", true, false),
		e("DEB01_2026-12-05_020000", false, false),
		e("DEB01_2026-12-04_030000", false, true),
		e("DEB01_2026-12-04_020000", false, false),
		e("DEB01_2026-12-03_020000", false, false),
		e("DEB01_2026-12-01_120000", true, false),
	}
	got := scheduledToPrune(entries, 2)
	if fmt.Sprint(got) != "[DEB01_2026-12-03_020000 DEB01_2026-12-04_020000]" {
		t.Errorf("pruned %v", got)
	}
	if got := scheduledToPrune(entries, 7); len(got) != 0 {
		t.Errorf("pruned %v with room to keep everything", got)
	}
}

func TestValidateBackupSchedule(t *testing.T) {
	if err := ValidateBackupSchedule(BackupSchedule{Time: "02:00", Days: []int{0, 6}}); err != nil {
		t.Errorf("valid schedule refused: %v", err)
	}
	for _, bad := range []BackupSchedule{
		{Time: "24:00", Days: []int{1}},
		{Time: "2:00", Days: []int{1}},
		{Time: "02:00; rm", Days: []int{1}},
		{Time: "02:00"},
		{Time: "02:00", Days: []int{7}},
		{Time: "02:00", Days: []int{1, 1}},
	} {
		if ValidateBackupSchedule(bad) == nil {
			t.Errorf("ValidateBackupSchedule(%+v) accepted", bad)
		}
	}
}

func TestSetBackupScheduleKeepsBackupFolder(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := SaveConfig(cfgPath, Config{DisksRoot: "/gone/disks", BackupDir: "/mnt/backup"}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := SetBackupSchedule(cfgPath, dir, LocalNodeName, &BackupSchedule{Time: "02:00", Days: []int{1}}); err != nil {
		t.Fatalf("SetBackupSchedule: %v", err)
	}
	data, _ := os.ReadFile(cfgPath)
	var cfg Config
	json.Unmarshal(data, &cfg)
	if cfg.DisksRoot != "/gone/disks" || cfg.BackupDir != "/mnt/backup" || cfg.BackupSchedule == nil || cfg.BackupSchedule.Time != "02:00" {
		t.Errorf("config after SetBackupSchedule = %+v", cfg)
	}
}

func TestFoundBackupEntriesAnyDepthNeedArchiveAndSafePaths(t *testing.T) {
	note := func(vmName, name, host string, created time.Time) string {
		b, _ := json.Marshal(BackupNote{Name: name, VM: vmName, Host: host, Created: created, SHA256: "x"})
		return string(b)
	}
	day := func(d int) time.Time { return time.Date(2026, 12, d, 2, 0, 0, 0, time.UTC) }
	files := docker.BackupFiles{
		Host: "server",
		Notes: []string{
			"server/DEB01/DEB01_2026-12-05_020000 " + note("DEB01", "DEB01_2026-12-05_020000", "server", day(5)),
			"W11_2026-12-06_020000 " + note("W11", "W11_2026-12-06_020000", "desktop", day(6)),
			"copy/DEB01_2026-12-04_020000 " + note("DEB01", "DEB01_2026-12-01_020000", "server", day(4)), // its name is not its file's
			"copy/DEB01_2026-12-03_020000 " + note("../x", "DEB01_2026-12-03_020000", "server", day(3)),
			"../etc/etc_2026-12-08_020000 " + note("etc", "etc_2026-12-08_020000", "x", day(8)),
			"old/DEB01_2026-12-02_020000 " + note("DEB01", "DEB01_2026-12-02_020000", "server", day(2)), // its archive is gone
		},
		Archives: []string{"server/DEB01/DEB01_2026-12-05_020000", "W11_2026-12-06_020000", "copy/DEB01_2026-12-04_020000",
			"copy/DEB01_2026-12-03_020000", "../etc/etc_2026-12-08_020000", "copy/WEB.01_2026-12-07_020000"},
	}
	var got []string
	for _, e := range foundBackupEntries(files) {
		got = append(got, fmt.Sprintf("%s|%s|%s|%s|%v", e.Dir, e.Host, e.VM, e.Name, e.Incomplete))
	}
	want := "[.|desktop|W11|W11_2026-12-06_020000|false server/DEB01|server|DEB01|DEB01_2026-12-05_020000|false " +
		"copy||WEB.01|WEB.01_2026-12-07_020000|true copy||DEB01|DEB01_2026-12-04_020000|true copy||DEB01|DEB01_2026-12-03_020000|true]"
	if fmt.Sprint(got) != want {
		t.Errorf("entries = %v\nwant %v", got, want)
	}
}

func TestValidateBackupPathAllowsTwoFolders(t *testing.T) {
	for _, ok := range []string{".", "DEB01", "LABSERVER/DEB01"} {
		if err := ValidateBackupPath(ok); err != nil {
			t.Errorf("ValidateBackupPath(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "..", "a/..", "a/b/c", "/a", "a b", "a/"} {
		if ValidateBackupPath(bad) == nil {
			t.Errorf("ValidateBackupPath(%q) accepted", bad)
		}
	}
}
