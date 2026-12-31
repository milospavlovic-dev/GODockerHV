package vm

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func diskFolder(t *testing.T, name string, files ...string) fileOps {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(root, name, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return localFileOps{root: root}
}

func TestRemovingAnExtraDiskKeepsTheOthersFiles(t *testing.T) {
	ops := diskFolder(t, "web", "web-data1.qcow2", "web-data2.qcow2")
	req := CreateRequest{Name: "web", ExtraDiskSizes: []string{"20G", "50G"}}
	if err := changeExtraDisks(ops, &req, []string{"50G"}, []int{2}); err != nil {
		t.Fatalf("changeExtraDisks: %v", err)
	}
	if !slices.Equal(req.ExtraDiskSizes, []string{"50G"}) || !slices.Equal(req.diskIndex(), []int{2}) {
		t.Errorf("got %v %v, want [50G] on data2", req.ExtraDiskSizes, req.diskIndex())
	}
	if err := changeExtraDisks(ops, &req, []string{"50G", "10G"}, []int{2, 0}); err != nil {
		t.Fatalf("changeExtraDisks: %v", err)
	}
	if !slices.Equal(req.ExtraDiskIndex, []int{2, 3}) {
		t.Errorf("new disk got %v, want data3", req.ExtraDiskIndex)
	}
}

func TestNewExtraDiskNeverTakesARemovedDisksFile(t *testing.T) {
	ops := diskFolder(t, "web", "web-data1.qcow2", "web-data2.qcow2")
	req := CreateRequest{Name: "web"}
	if err := changeExtraDisks(ops, &req, []string{"10G", "11G"}, []int{0, 0}); err != nil {
		t.Fatalf("changeExtraDisks: %v", err)
	}
	if !slices.Equal(req.ExtraDiskIndex, []int{3, 4}) {
		t.Errorf("new disks got %v, want data3 and data4", req.ExtraDiskIndex)
	}
}

func TestChangeExtraDisksRefusesWhatItCantTell(t *testing.T) {
	ops := diskFolder(t, "web")
	old := CreateRequest{Name: "web", ExtraDiskSizes: []string{"20G", "50G"}}
	for name, c := range map[string]struct {
		sizes []string
		index []int
	}{
		"removed without numbers": {[]string{"50G"}, nil},
		"unknown disk":            {[]string{"50G"}, []int{7}},
		"one disk twice":          {[]string{"20G", "20G"}, []int{1, 1}},
		"counts differ":           {[]string{"20G"}, []int{1, 2}},
	} {
		req := old
		if err := changeExtraDisks(ops, &req, c.sizes, c.index); err == nil {
			t.Errorf("%s: accepted, got %v %v", name, req.ExtraDiskSizes, req.ExtraDiskIndex)
		}
	}
	req := old
	if err := changeExtraDisks(ops, &req, []string{"20G", "50G", "5G"}, nil); err != nil {
		t.Errorf("adding a disk without numbers: %v", err)
	} else if !slices.Equal(req.ExtraDiskIndex, []int{1, 2, 3}) {
		t.Errorf("got %v, want 1 2 3", req.ExtraDiskIndex)
	}
}

func TestCheckFoldersNamesTheMissingOne(t *testing.T) {
	node := Node{Name: "h", DisksRoot: "/d", ISORepo: "/i", VMsDir: "/v"}
	if err := checkFolders(node); err != nil {
		t.Errorf("complete node refused: %v", err)
	}
	node.ISORepo = ""
	if err := checkFolders(node); err == nil {
		t.Errorf("a node without its ISO folder was accepted")
	}
}
