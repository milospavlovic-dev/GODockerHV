// Package host reads basic Debian/Linux host info — for the local machine
// directly from /proc and /etc/os-release, for a remote node from the
// same files' content fetched over SSH (see RemoteInfoScript and
// dockerhv/internal/docker.RunSSHCommand) — no Docker involved either
// way, since this describes the machine a VM's container runs on, not any
// VM container itself.
package host

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

type Info struct {
	Hostname   string  `json:"hostname"`
	OSName     string  `json:"os_name"`
	Kernel     string  `json:"kernel"`
	CPUCores   int     `json:"cpu_cores"`
	CPUPercent float64 `json:"cpu_percent"`
	MemUsedMB  uint64  `json:"mem_used_mb"`
	MemTotalMB uint64  `json:"mem_total_mb"`
	// The GODockerHV installed on a remote host, "none" when there is none;
	// unset for the local node (the page header shows this app's own) and
	// when the host couldn't be asked.
	AppVersion string `json:"app_version,omitempty"`
	// That GODockerHV's own dashboard, when it runs as a service there.
	AppURL string `json:"app_url,omitempty"`
}

// remoteInfoSep is the byte RemoteInfoScript's remote `printf '\001'` calls
// emit between fields — a control byte that can't appear in a hostname,
// /etc/os-release, uname -r, nproc, or /proc output, so splitting on it
// never collides with real content.
const remoteInfoSep = "\x01"

// RemoteInfoScript is run as a single remote shell command (see
// dockerhv/internal/docker.RunSSHCommand) to gather, in one round trip,
// everything GetRemote needs to build the same Info shape Get() builds
// from local files — order must match GetRemote's split.
const RemoteInfoScript = `hostname; printf '\001'; cat /etc/os-release 2>/dev/null; printf '\001'; uname -r; printf '\001'; nproc; printf '\001'; cat /proc/stat; printf '\001'; cat /proc/meminfo`

func parseOSRelease(data []byte) string {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if name, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(name, `"`)
		}
	}
	return ""
}

func osName() string {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	if name := parseOSRelease(data); name != "" {
		return name
	}
	return runtime.GOOS
}

func kernelVersion() string {
	data, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(data))
}

// cpuSample is a previous /proc/stat aggregate CPU line, kept so CPU% can
// be computed as a delta between successive polls (same approach as the
// per-container Docker stats — see internal/docker/stats.go).
type cpuSample struct {
	idle  uint64
	total uint64
}

// cpuSamps is keyed by "" for the local machine, or a node name for a
// remote one — so polling several hosts every 3s tracks each one's own
// CPU delta independently instead of clobbering a single shared sample.
var (
	cpuMu    sync.Mutex
	cpuSamps = map[string]cpuSample{}
)

// parseProcStatCPU parses /proc/stat's aggregate "cpu " line: user, nice,
// system, idle, iowait, irq, softirq, steal, ...
func parseProcStatCPU(data []byte) (idle, total uint64, ok bool) {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	if !scanner.Scan() {
		return 0, 0, false
	}
	fields := strings.Fields(scanner.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var vals []uint64
	for _, f := range fields[1:] {
		v, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			break
		}
		vals = append(vals, v)
	}
	if len(vals) < 4 {
		return 0, 0, false
	}
	// guest and guest_nice (the 9th and 10th) are already in user and nice.
	for _, v := range vals[:min(len(vals), 8)] {
		total += v
	}
	idle = vals[3] // idle
	if len(vals) > 4 {
		idle += vals[4] // + iowait
	}
	return idle, total, true
}

func readProcStatCPU() (idle, total uint64, ok bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	return parseProcStatCPU(data)
}

// cpuPercentFor computes CPU% as a delta against the previous sample taken
// under this same key. 0 on that key's very first call (no prior sample
// yet to diff against) and meaningful from the second call on — fine
// given the dashboard polls every host continuously.
func cpuPercentFor(key string, idle, total uint64, ok bool) float64 {
	if !ok {
		return 0
	}

	cpuMu.Lock()
	defer cpuMu.Unlock()
	prev := cpuSamps[key]
	cpuSamps[key] = cpuSample{idle: idle, total: total}
	if prev.total == 0 {
		return 0
	}

	idleDelta := float64(idle) - float64(prev.idle)
	totalDelta := float64(total) - float64(prev.total)
	if totalDelta <= 0 {
		return 0
	}
	return (1 - idleDelta/totalDelta) * 100.0
}

func cpuPercent() float64 {
	idle, total, ok := readProcStatCPU()
	return cpuPercentFor("", idle, total, ok)
}

func parseMemInfo(data []byte) (usedMB, totalMB uint64) {
	var totalKB, availKB uint64
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB, _ = strconv.ParseUint(fields[1], 10, 64)
		case "MemAvailable:":
			availKB, _ = strconv.ParseUint(fields[1], 10, 64)
		}
	}
	if totalKB == 0 {
		return 0, 0
	}
	usedKB := totalKB - availKB
	return usedKB / 1024, totalKB / 1024
}

func memInfo() (usedMB, totalMB uint64) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	return parseMemInfo(data)
}

// Get returns a fresh local snapshot. CPU% is 0 on the very first call (no
// prior sample yet to diff against) and meaningful from the second call on
// — fine given the dashboard polls this continuously.
func Get() Info {
	memUsed, memTotal := memInfo()
	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}
	return Info{
		Hostname:   hostname,
		OSName:     osName(),
		Kernel:     kernelVersion(),
		CPUCores:   runtime.NumCPU(),
		CPUPercent: cpuPercent(),
		MemUsedMB:  memUsed,
		MemTotalMB: memTotal,
	}
}

// GetRemote parses raw — RemoteInfoScript's output fetched over SSH for
// node key — into the same Info shape Get() returns for the local
// machine. key feeds cpuPercentFor's per-host delta tracking, so several
// remote nodes polled every 3s never clobber each other's previous CPU
// sample.
func GetRemote(key, raw string) (Info, error) {
	parts := strings.Split(raw, remoteInfoSep)
	if len(parts) != 6 {
		return Info{}, fmt.Errorf("unexpected remote host-info output (%d fields, want 6)", len(parts))
	}
	hostname := strings.TrimSpace(parts[0])
	osRelease := parseOSRelease([]byte(parts[1]))
	if osRelease == "" {
		osRelease = "unknown"
	}
	kernel := strings.TrimSpace(parts[2])
	cores, _ := strconv.Atoi(strings.TrimSpace(parts[3]))
	idle, total, ok := parseProcStatCPU([]byte(parts[4]))
	cpu := cpuPercentFor(key, idle, total, ok)
	usedMB, totalMB := parseMemInfo([]byte(parts[5]))
	return Info{
		Hostname:   hostname,
		OSName:     osRelease,
		Kernel:     kernel,
		CPUCores:   cores,
		CPUPercent: cpu,
		MemUsedMB:  usedMB,
		MemTotalMB: totalMB,
	}, nil
}
