package vm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRandomVNCPasswordIsEightUnambiguousChars(t *testing.T) {
	pw, err := randomVNCPassword()
	if err != nil {
		t.Fatalf("randomVNCPassword() error: %v", err)
	}
	if len(pw) != 8 {
		t.Fatalf("len(%q) = %d, want 8", pw, len(pw))
	}
	for _, c := range pw {
		if !strings.ContainsRune(vncPasswordChars, c) {
			t.Errorf("password %q contains char %q not in the allowed set", pw, c)
		}
	}
}

func TestEnsureVNCPasswordPersists(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "myvm"), 0o700); err != nil {
		t.Fatal(err)
	}
	diskFS := localFileOps{root: root}

	if err := ensureVNCPassword(diskFS, "myvm"); err != nil {
		t.Fatalf("ensureVNCPassword() error: %v", err)
	}
	pwPath := filepath.Join(root, "myvm", "vnc.pwd")
	first, err := os.ReadFile(pwPath)
	if err != nil {
		t.Fatalf("reading %s: %v", pwPath, err)
	}
	if len(first) != 8 {
		t.Fatalf("written password len = %d, want 8", len(first))
	}

	// Calling it again (simulating a Modify/recreate) must not overwrite an
	// existing password — same "generate once, reuse" contract as UUID/MAC.
	if err := ensureVNCPassword(diskFS, "myvm"); err != nil {
		t.Fatalf("ensureVNCPassword() second call error: %v", err)
	}
	second, err := os.ReadFile(pwPath)
	if err != nil {
		t.Fatalf("reading %s: %v", pwPath, err)
	}
	if string(first) != string(second) {
		t.Errorf("password changed across calls: %q -> %q", first, second)
	}
}

func TestCreateRejectsTamperedMetaBeforeTouchingDisk(t *testing.T) {
	node := Node{Name: LocalNodeName, VMsDir: t.TempDir(), DisksRoot: t.TempDir()}
	req := CreateRequest{OSType: "Linux", Name: "vm1", DiskSize: "64G; touch /tmp/pwned"}

	if _, err := Create(context.Background(), nil, node, nil, req); err == nil {
		t.Fatalf("Create() with injected DiskSize = nil error, want validation error")
	}
	for _, dir := range []string{node.VMsDir, node.DisksRoot} {
		if _, err := os.Stat(filepath.Join(dir, "vm1")); !os.IsNotExist(err) {
			t.Errorf("%s/vm1 exists after rejected Create (stat err %v), want nothing created", dir, err)
		}
	}
}

func TestOnlyWindowsGetsTheHostTimeZone(t *testing.T) {
	m := clockMounts("Windows")
	if len(m) != 1 || m[0].Source != "/etc/localtime" || m[0].Target != "/etc/localtime" || !m[0].ReadOnly {
		t.Errorf("Windows: %+v", m)
	}
	if m := clockMounts("Linux"); m != nil {
		t.Errorf("Linux keeps UTC: %+v", m)
	}
}
