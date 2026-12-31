package docker

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// cpuLineRe/ramLineRe/diskCreateRe pull the wizard's original allocation
// choices back out of a rendered start.sh, for VMs with no vm.json to read
// instead — namely ones created by the old bash app, which never wrote a
// structured record of "how much CPU/RAM/disk was assigned". Anchored
// patterns match the exact, unchanging literal text the render.StartScript
// templates always produce (both apps share the same template content).
var (
	cpuLineRe    = regexp.MustCompile(`-smp (\d+),sockets=\d+,cores=(\d+),threads=(\d+)`)
	ramLineRe    = regexp.MustCompile(`-m (\d+)\b`)
	diskCreateRe = regexp.MustCompile(`qemu-img create -f qcow2 (\S+)\.qcow2 (\S+)`)
)

// DiskUsage is one virtual disk's allocated size and current on-disk usage.
// A VM has exactly one boot disk plus zero or more extra data disks (added
// via the wizard or Modify) — each needs its own figure since a second disk
// commonly holds something like a database whose fill level matters on its
// own, not blended into the boot disk's.
type DiskUsage struct {
	Label   string `json:"label"` // "boot", "data1", "data2", ...
	AllocMB uint64 `json:"alloc_mb"`
	UsedMB  uint64 `json:"used_mb"`
}

// Allocation is what the wizard originally assigned to a VM, as opposed to
// Stats' live usage — "how big is the box" vs "how full is it right now".
type Allocation struct {
	Cores      int         `json:"cores,omitempty"`
	Threads    int         `json:"threads,omitempty"`
	RAMAllocMB uint64      `json:"ram_alloc_mb,omitempty"`
	Disks      []DiskUsage `json:"disks,omitempty"`
}

// vmMeta is the subset of vm.CreateRequest's fields readAllocation needs
// from a VM's saved vm.json. Duplicated here rather than importing
// dockerhv/internal/vm, which already imports this package — that would be
// an import cycle.
type vmMeta struct {
	DiskSize       string   `json:"disk_size"`
	ExtraDiskSizes []string `json:"extra_disk_sizes"`
	ExtraDiskIndex []int    `json:"extra_disk_index"`
	Cores          int      `json:"cores"`
	Threads        int      `json:"threads"`
	RAMGB          int      `json:"ram_gb"`
}

// ExtraDiskIndex gives the N of each extra disk's <name>-dataN.qcow2: saved
// is vm.json's extra_disk_index, which a VM whose disks never changed
// doesn't have (they are 1, 2, 3… then).
func ExtraDiskIndex(saved []int, disks int) []int {
	if len(saved) == disks {
		return saved
	}
	out := make([]int, disks)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// readAllocation resolves a VM's originally-assigned CPU/RAM/disk sizing,
// preferring its saved vm.json (diskDir/vm.json — written by vm.Create and
// kept current by every Modify) since that's a structured record of exactly
// what was asked for. Only VMs that predate vm.json (created by the old
// bash app) fall back to regex-parsing appDir/start.sh's rendered
// -smp/-m/qemu-img create lines.
func readAllocation(appDir, diskDir, vmName string) (Allocation, bool) {
	if alloc, ok := readAllocationFromMeta(diskDir, vmName); ok {
		return alloc, true
	}
	return readAllocationFromStartSh(appDir, diskDir, vmName)
}

// readAllocationFromMeta builds an Allocation straight from vm.json's own
// fields, stat-ing each qcow2 file in diskDir for its current on-disk usage.
// Disk order matches vm.json's ExtraDiskSizes order (the same order
// render.StartScript emits them in), so index 0 is always the boot disk.
func readAllocationFromMeta(diskDir, vmName string) (Allocation, bool) {
	data, err := os.ReadFile(diskDir + "/vm.json")
	if err != nil {
		return Allocation{}, false
	}
	return allocationFromMeta(data, vmName, func(basename string) (int64, bool) {
		info, err := os.Stat(diskDir + "/" + basename + ".qcow2")
		if err != nil {
			return 0, false
		}
		return info.Size(), true
	})
}

// allocationFromMeta builds an Allocation from vm.json's bytes; sizeOf
// gives a disk file's size in bytes by its basename.
func allocationFromMeta(data []byte, vmName string, sizeOf func(basename string) (int64, bool)) (Allocation, bool) {
	var meta vmMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return Allocation{}, false
	}

	alloc := Allocation{
		Cores:      meta.Cores,
		Threads:    meta.Threads,
		RAMAllocMB: uint64(meta.RAMGB) * 1024,
	}

	addDisk := func(label, basename, humanSize string) {
		bytes, err := parseHumanSize(humanSize)
		if err != nil {
			return
		}
		var usedMB uint64
		if size, ok := sizeOf(basename); ok {
			usedMB = uint64(size) / (1024 * 1024)
		}
		alloc.Disks = append(alloc.Disks, DiskUsage{Label: label, AllocMB: bytes / (1024 * 1024), UsedMB: usedMB})
	}
	addDisk("boot", vmName, meta.DiskSize)
	for i, n := range ExtraDiskIndex(meta.ExtraDiskIndex, len(meta.ExtraDiskSizes)) {
		addDisk(fmt.Sprintf("data%d", n), fmt.Sprintf("%s-data%d", vmName, n), meta.ExtraDiskSizes[i])
	}

	return alloc, true
}

// readAllocationFromStartSh parses appDir/start.sh (appDir is the host
// directory bind-mounted at /data) for the original -smp/-m/qemu-img create
// values, and stats each qcow2 file (in diskDir) for actual on-disk usage.
// Disks are returned in the order start.sh creates them, so index 0 is
// always the boot disk. Only reached for VMs with no vm.json to read
// instead (see readAllocation) — a future .tpl reformat of these lines
// would only silently degrade allocation info for that legacy population,
// not for any VM this app itself created.
func readAllocationFromStartSh(appDir, diskDir, vmName string) (Allocation, bool) {
	data, err := os.ReadFile(appDir + "/start.sh")
	if err != nil {
		return Allocation{}, false
	}
	content := string(data)

	var alloc Allocation
	if m := cpuLineRe.FindStringSubmatch(content); m != nil {
		alloc.Cores, _ = strconv.Atoi(m[2])
		alloc.Threads, _ = strconv.Atoi(m[3])
	}
	if m := ramLineRe.FindStringSubmatch(content); m != nil {
		mb, _ := strconv.ParseUint(m[1], 10, 64)
		alloc.RAMAllocMB = mb
	}

	for _, m := range diskCreateRe.FindAllStringSubmatch(content, -1) {
		bytes, err := parseHumanSize(m[2])
		if err != nil {
			continue
		}
		base := path.Base(m[1])
		label := "boot"
		if base != vmName {
			label = strings.TrimPrefix(base, vmName+"-")
		}
		var usedMB uint64
		if info, err := os.Stat(diskDir + "/" + base + ".qcow2"); err == nil {
			usedMB = uint64(info.Size()) / (1024 * 1024)
		}
		alloc.Disks = append(alloc.Disks, DiskUsage{
			Label:   label,
			AllocMB: bytes / (1024 * 1024),
			UsedMB:  usedMB,
		})
	}

	return alloc, true
}

// parseHumanSize parses qemu-img-style sizes ("128G", "64M", "1T", "512K"),
// the only format the wizard's disk-size fields ever produce.
func parseHumanSize(s string) (uint64, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	multiplier := uint64(1)
	switch {
	case strings.HasSuffix(s, "T"):
		multiplier = 1024 * 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "T")
	case strings.HasSuffix(s, "G"):
		multiplier = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		multiplier = 1024 * 1024
		s = strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "K"):
		multiplier = 1024
		s = strings.TrimSuffix(s, "K")
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return uint64(n * float64(multiplier)), nil
}
