package docker

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"dockerhv/internal/render"
)

func TestParseHumanSizeSuffixes(t *testing.T) {
	cases := map[string]uint64{
		"512K":  512 << 10,
		"64M":   64 << 20,
		"128G":  128 << 30,
		"1T":    1 << 40,
		"64g":   64 << 30,
		" 32G ": 32 << 30,
		"1024":  1024,
		"1.5G":  3 << 29,
	}
	for in, want := range cases {
		got, err := parseHumanSize(in)
		if err != nil {
			t.Errorf("parseHumanSize(%q) error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("parseHumanSize(%q) = %d, want %d", in, got, want)
		}
	}

	for _, in := range []string{"", "G", "abc", "12X"} {
		if _, err := parseHumanSize(in); err == nil {
			t.Errorf("parseHumanSize(%q) = nil error, want error", in)
		}
	}
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func makeDiskFile(t *testing.T, path string, size int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("creating %s: %v", path, err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatalf("sizing %s: %v", path, err)
	}
}

func TestReadAllocationPrefersVMJSONOverStartSh(t *testing.T) {
	appDir, diskDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(diskDir, "vm.json"),
		[]byte(`{"disk_size":"64G","extra_disk_sizes":["32G","1T"],"cores":4,"threads":2,"ram_gb":8}`))
	writeFile(t, filepath.Join(appDir, "start.sh"),
		[]byte("-smp 2,sockets=1,cores=1,threads=2 \\\n-m 2048 \\\n"))
	makeDiskFile(t, filepath.Join(diskDir, "vm1.qcow2"), 3<<20)
	makeDiskFile(t, filepath.Join(diskDir, "vm1-data2.qcow2"), 5<<20)

	alloc, ok := readAllocation(appDir, diskDir, "vm1")
	if !ok {
		t.Fatalf("readAllocation() ok = false, want true")
	}
	if alloc.Cores != 4 || alloc.Threads != 2 {
		t.Errorf("cores/threads = %d/%d, want 4/2 from vm.json", alloc.Cores, alloc.Threads)
	}
	if alloc.RAMAllocMB != 8192 {
		t.Errorf("RAMAllocMB = %d, want 8192", alloc.RAMAllocMB)
	}
	want := []DiskUsage{
		{Label: "boot", AllocMB: 64 << 10, UsedMB: 3},
		{Label: "data1", AllocMB: 32 << 10, UsedMB: 0},
		{Label: "data2", AllocMB: 1 << 20, UsedMB: 5},
	}
	if len(alloc.Disks) != len(want) {
		t.Fatalf("Disks = %+v, want %+v", alloc.Disks, want)
	}
	for i := range want {
		if alloc.Disks[i] != want[i] {
			t.Errorf("Disks[%d] = %+v, want %+v", i, alloc.Disks[i], want[i])
		}
	}
}

func TestReadAllocationSkipsUnparseableExtraDisk(t *testing.T) {
	diskDir := t.TempDir()
	writeFile(t, filepath.Join(diskDir, "vm.json"),
		[]byte(`{"disk_size":"64G","extra_disk_sizes":["bogus","16G"]}`))

	alloc, ok := readAllocationFromMeta(diskDir, "vm1")
	if !ok {
		t.Fatalf("readAllocationFromMeta() ok = false, want true")
	}
	if len(alloc.Disks) != 2 || alloc.Disks[0].Label != "boot" || alloc.Disks[1].Label != "data2" {
		t.Errorf("Disks = %+v, want boot + data2 (data1 skipped, labels keep their index)", alloc.Disks)
	}
}

func TestReadAllocationRejectsCorruptVMJSON(t *testing.T) {
	diskDir := t.TempDir()
	writeFile(t, filepath.Join(diskDir, "vm.json"), []byte(`{not json`))

	if _, ok := readAllocationFromMeta(diskDir, "vm1"); ok {
		t.Errorf("readAllocationFromMeta() on corrupt vm.json ok = true, want false")
	}
}

func TestReadAllocationWithNoFilesReportsNotOK(t *testing.T) {
	if _, ok := readAllocation(t.TempDir(), t.TempDir(), "vm1"); ok {
		t.Errorf("readAllocation() with no vm.json or start.sh ok = true, want false")
	}
}

// The start.sh fallback regexes must keep matching what the real templates
// render; a template reformat would otherwise silently blank legacy VMs'
// allocation in the dashboard.
func TestReadAllocationParsesEveryRenderedTemplate(t *testing.T) {
	for _, osType := range []string{"Linux", "Windows"} {
		appDir, diskDir := t.TempDir(), t.TempDir()
		var buf bytes.Buffer
		err := render.StartScript(&buf, osType, render.Data{
			VMName: "vm1", DiskSize: "64G",
			CPUCount: 8, Cores: 4, Threads: 2, RAMMB: 6144,
			ExtraDisks: []render.ExtraDisk{{Index: 1, Size: "32G"}},
		})
		if err != nil {
			t.Fatalf("%s: rendering start.sh: %v", osType, err)
		}
		writeFile(t, filepath.Join(appDir, "start.sh"), buf.Bytes())
		makeDiskFile(t, filepath.Join(diskDir, "vm1.qcow2"), 2<<20)

		alloc, ok := readAllocation(appDir, diskDir, "vm1")
		if !ok {
			t.Errorf("%s: readAllocation() ok = false, want true", osType)
			continue
		}
		if alloc.Cores != 4 || alloc.Threads != 2 || alloc.RAMAllocMB != 6144 {
			t.Errorf("%s: cores/threads/ram = %d/%d/%d, want 4/2/6144",
				osType, alloc.Cores, alloc.Threads, alloc.RAMAllocMB)
		}
		want := []DiskUsage{
			{Label: "boot", AllocMB: 64 << 10, UsedMB: 2},
			{Label: "data1", AllocMB: 32 << 10},
		}
		if len(alloc.Disks) != len(want) {
			t.Errorf("%s: Disks = %+v, want %+v", osType, alloc.Disks, want)
			continue
		}
		for i := range want {
			if alloc.Disks[i] != want[i] {
				t.Errorf("%s: Disks[%d] = %+v, want %+v", osType, i, alloc.Disks[i], want[i])
			}
		}
	}
}

func TestAllocationReadsTheNumberedDiskFile(t *testing.T) {
	alloc, ok := allocationFromMeta([]byte(`{"disk_size":"64G","extra_disk_sizes":["50G"],"extra_disk_index":[2]}`), "web",
		func(name string) (int64, bool) { return 7 << 20, name == "web-data2" })
	if !ok || len(alloc.Disks) != 2 {
		t.Fatalf("got %+v, %v", alloc, ok)
	}
	if d := alloc.Disks[1]; d.Label != "data2" || d.UsedMB != 7 {
		t.Errorf("got %+v, want data2 with 7 MB used", d)
	}
}
