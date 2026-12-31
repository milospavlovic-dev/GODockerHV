package host

import (
	"bufio"
	"strings"
	"testing"
)

func TestParseOSReleaseExtractsPrettyName(t *testing.T) {
	data := []byte("NAME=\"Debian GNU/Linux\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nVERSION_ID=\"13\"\n")
	got := parseOSRelease(data)
	want := "Debian GNU/Linux 13 (trixie)"
	if got != want {
		t.Errorf("parseOSRelease() = %q, want %q", got, want)
	}
}

func TestParseOSReleaseMissingPrettyNameReturnsEmpty(t *testing.T) {
	data := []byte("NAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\n")
	if got := parseOSRelease(data); got != "" {
		t.Errorf("parseOSRelease() = %q, want empty", got)
	}
}

func TestParseProcStatCPUParsesAggregateLine(t *testing.T) {
	// user nice system idle iowait irq softirq steal
	data := []byte("cpu  100 0 50 800 20 0 0 0\ncpu0 50 0 25 400 10 0 0 0\n")
	idle, total, ok := parseProcStatCPU(data)
	if !ok {
		t.Fatalf("parseProcStatCPU() ok = false, want true")
	}
	wantIdle := uint64(800 + 20) // idle + iowait
	wantTotal := uint64(100 + 0 + 50 + 800 + 20 + 0 + 0 + 0)
	if idle != wantIdle || total != wantTotal {
		t.Errorf("parseProcStatCPU() = (idle=%d, total=%d), want (idle=%d, total=%d)", idle, total, wantIdle, wantTotal)
	}
}

func TestParseProcStatCPURejectsMissingCPULine(t *testing.T) {
	if _, _, ok := parseProcStatCPU([]byte("not the cpu line\n")); ok {
		t.Errorf("parseProcStatCPU() ok = true for malformed input, want false")
	}
}

func TestParseMemInfoComputesUsedFromAvailable(t *testing.T) {
	data := []byte("MemTotal:       16384000 kB\nMemFree:         2048000 kB\nMemAvailable:    4096000 kB\n")
	usedMB, totalMB := parseMemInfo(data)
	wantTotalMB := uint64(16384000 / 1024)
	wantUsedMB := uint64((16384000 - 4096000) / 1024)
	if usedMB != wantUsedMB || totalMB != wantTotalMB {
		t.Errorf("parseMemInfo() = (used=%d, total=%d), want (used=%d, total=%d)", usedMB, totalMB, wantUsedMB, wantTotalMB)
	}
}

func TestCPUPercentForFirstSampleIsZero(t *testing.T) {
	if pct := cpuPercentFor("test-first-sample", 100, 1000, true); pct != 0 {
		t.Errorf("cpuPercentFor() first call = %v, want 0", pct)
	}
}

func TestCPUPercentForComputesDeltaAgainstSameKey(t *testing.T) {
	key := "test-delta-key"
	cpuPercentFor(key, 800, 1000, true) // seed the first sample
	pct := cpuPercentFor(key, 850, 1200, true)
	// idleDelta=50, totalDelta=200 -> busy = 1 - 50/200 = 0.75 -> 75%
	if want := 75.0; pct != want {
		t.Errorf("cpuPercentFor() second call = %v, want %v", pct, want)
	}
}

func TestCPUPercentForKeysDoNotClobberEachOther(t *testing.T) {
	cpuPercentFor("host-a", 100, 1000, true)
	cpuPercentFor("host-b", 500, 1000, true)
	// host-a's next sample should diff against host-a's own prior sample
	// (idle 100/total 1000), not host-b's, even though host-b was sampled
	// in between.
	pct := cpuPercentFor("host-a", 200, 2000, true)
	// idleDelta=100, totalDelta=1000 -> busy = 1 - 100/1000 = 0.9 -> 90%
	if want := 90.0; pct != want {
		t.Errorf("cpuPercentFor(\"host-a\") = %v, want %v (remote node's sample clobbered local's)", pct, want)
	}
}

func TestGetRemoteParsesCombinedOutput(t *testing.T) {
	raw := strings.Join([]string{
		"labserver\n",
		"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n",
		"6.1.0-amd64\n",
		"4\n",
		"cpu  100 0 50 800 20 0 0 0\n",
		"MemTotal:       16384000 kB\nMemAvailable:    4096000 kB\n",
	}, remoteInfoSep)

	info, err := GetRemote("labserver", raw)
	if err != nil {
		t.Fatalf("GetRemote() error = %v", err)
	}
	if info.Hostname != "labserver" {
		t.Errorf("Hostname = %q, want %q", info.Hostname, "labserver")
	}
	if info.OSName != "Debian GNU/Linux 13 (trixie)" {
		t.Errorf("OSName = %q, want %q", info.OSName, "Debian GNU/Linux 13 (trixie)")
	}
	if info.Kernel != "6.1.0-amd64" {
		t.Errorf("Kernel = %q, want %q", info.Kernel, "6.1.0-amd64")
	}
	if info.CPUCores != 4 {
		t.Errorf("CPUCores = %d, want 4", info.CPUCores)
	}
	if info.MemTotalMB != 16384000/1024 {
		t.Errorf("MemTotalMB = %d, want %d", info.MemTotalMB, uint64(16384000/1024))
	}
}

func TestGetRemoteRejectsMalformedOutput(t *testing.T) {
	if _, err := GetRemote("bad-node", "too"+remoteInfoSep+"few"+remoteInfoSep+"fields"); err == nil {
		t.Errorf("GetRemote() error = nil, want an error for malformed output")
	}
}

func TestParseDefaultRouteReadsGatewayLittleEndian(t *testing.T) {
	route := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"tun0\t00000000\t0100080A\t0003\t0\t0\t0\t00000080\t0\t0\t0\n" +
		"br0\t0001A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n" +
		"br0\t00000000\t0101A8C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
	iface, gw := parseDefaultRoute(bufio.NewScanner(strings.NewReader(route)))
	if iface != "br0" || gw.String() != "192.168.1.1" {
		t.Errorf("parseDefaultRoute = %q, %v; want br0, 192.168.1.1", iface, gw)
	}
}

func TestParseRemoteNetKeepsTheLANSide(t *testing.T) {
	raw := "LABSERVER\n\x01" +
		"Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"enp1s0\t00000000\t0101A8C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
		"enp1s0\t0001A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n" +
		"\x01" +
		"1: lo    inet 127.0.0.1/8 scope host lo\\       valid_lft forever preferred_lft forever\n" +
		"2: enp1s0    inet 192.168.1.7/24 brd 192.168.1.255 scope global enp1s0\\       valid_lft forever preferred_lft forever\n" +
		"3: docker0    inet 172.17.0.1/16 brd 172.17.255.255 scope global docker0\\       valid_lft forever preferred_lft forever\n"
	name, ifaces, defIface, gw, err := ParseRemoteNet(raw)
	if err != nil {
		t.Fatalf("ParseRemoteNet: %v", err)
	}
	if name != "LABSERVER" {
		t.Errorf("hostname = %q", name)
	}
	if defIface != "enp1s0" || gw.String() != "192.168.1.1" {
		t.Errorf("default route = %s via %v, want enp1s0 via 192.168.1.1", defIface, gw)
	}
	if len(ifaces) != 1 || ifaces[0].Name != "enp1s0" || ifaces[0].Addr.String() != "192.168.1.7" || ifaces[0].Net.String() != "192.168.1.0/24" {
		t.Errorf("ifaces = %+v, want only enp1s0 192.168.1.7 in 192.168.1.0/24", ifaces)
	}
}

func TestGuestTimeIsNotCountedTwice(t *testing.T) {
	// user nice system idle iowait irq softirq steal guest guest_nice
	idle, total, ok := parseProcStatCPU([]byte("cpu  50 0 0 50 0 0 0 0 50 0\n"))
	if !ok || idle != 50 || total != 100 {
		t.Errorf("got idle %d of %d (%v), want 50 of 100", idle, total, ok)
	}
}
