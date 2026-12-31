package docker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadMetaFileTellsNoFileFromNoDisk(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadMetaFile(filepath.Join(dir, "vm.json")); err == nil {
		t.Errorf("an empty folder is not reported")
	}
	if err := os.WriteFile(filepath.Join(dir, "web.qcow2"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadMetaFile(filepath.Join(dir, "vm.json")); data != nil || err != nil {
		t.Errorf("folder without the file: %q, %v; want nothing", data, err)
	}
	if _, err := ReadMetaFile(filepath.Join(dir, "web", "vm.json")); err == nil {
		t.Errorf("a missing folder is not reported")
	}
}

func TestIsEthernetRefusesWhatIsNoCard(t *testing.T) {
	for _, iface := range []string{"lo", "no-such-card"} {
		if IsEthernet(iface) {
			t.Errorf("%s taken for a network card", iface)
		}
	}
}
