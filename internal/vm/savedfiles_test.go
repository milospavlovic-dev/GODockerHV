package vm

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSavedFilesComeBackAsTheyWere(t *testing.T) {
	vms, disks := diskFolder(t, "web").(localFileOps), diskFolder(t, "web").(localFileOps)
	write := func(root, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "web", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(vms.root, "start.sh", "old start")
	write(disks.root, "vm.json", "old meta")
	restore, err := saveFiles(vms, disks, "web")
	if err != nil {
		t.Fatalf("saveFiles: %v", err)
	}
	write(vms.root, "start.sh", "new start")
	write(disks.root, "vm.json", "new meta")
	if err := restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for path, want := range map[string]string{filepath.Join(vms.root, "web", "start.sh"): "old start", filepath.Join(disks.root, "web", "vm.json"): "old meta"} {
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}
