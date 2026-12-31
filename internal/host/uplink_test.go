package host

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testIfaces(t *testing.T) []Iface {
	t.Helper()
	var out []Iface
	for _, spec := range []struct{ name, cidr string }{
		{"eth0", "192.168.1.30/24"},
		{"vlan20", "10.20.0.5/16"},
	} {
		ip, n, err := net.ParseCIDR(spec.cidr)
		if err != nil {
			t.Fatalf("parsing %s: %v", spec.cidr, err)
		}
		out = append(out, Iface{Name: spec.name, Addr: ip.To4(), Net: n})
	}
	return out
}

func TestFindUplinkPicksInterfaceContainingIP(t *testing.T) {
	up, err := FindUplink(net.ParseIP("10.20.3.4"), net.ParseIP("10.20.0.1"), testIfaces(t))
	if err != nil {
		t.Fatalf("FindUplink: %v", err)
	}
	if up.Iface != "vlan20" || up.Subnet.String() != "10.20.0.0/16" {
		t.Errorf("got %s %s, want vlan20 10.20.0.0/16", up.Iface, up.Subnet)
	}
}

func TestFindUplinkRejectsBadAddresses(t *testing.T) {
	ifs := testIfaces(t)
	cases := map[string][2]string{
		"not in any network": {"172.16.0.9", "172.16.0.1"},
		"own address":        {"192.168.1.30", "192.168.1.1"},
		"gateway elsewhere":  {"192.168.1.11", "10.20.0.1"},
		"same as gateway":    {"192.168.1.1", "192.168.1.1"},
		"network address":    {"192.168.1.0", "192.168.1.1"},
		"broadcast address":  {"192.168.1.255", "192.168.1.1"},
		"IPv6":               {"fd00::5", "fd00::1"},
	}
	for name, c := range cases {
		if _, err := FindUplink(net.ParseIP(c[0]), net.ParseIP(c[1]), ifs); err == nil {
			t.Errorf("%s: %s via %s accepted", name, c[0], c[1])
		}
	}
}

func TestFindUplinkListsHostNetworksWhenNothingMatches(t *testing.T) {
	_, err := FindUplink(net.ParseIP("172.16.0.9"), net.ParseIP("172.16.0.1"), testIfaces(t))
	if err == nil || !strings.Contains(err.Error(), "192.168.1.0/24 (eth0)") {
		t.Errorf("error should list host networks, got %v", err)
	}
}

func TestNeighHasLLAddr(t *testing.T) {
	if !neighHasLLAddr([]byte("192.168.1.2 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n")) {
		t.Errorf("reachable neighbour not detected")
	}
	for _, s := range []string{"", "192.168.1.9 FAILED\n", "192.168.1.9 INCOMPLETE\n"} {
		if neighHasLLAddr([]byte(s)) {
			t.Errorf("%q treated as in use", s)
		}
	}
}

func TestRemoteAddressInUseScriptRefusesOddInterfaces(t *testing.T) {
	ip := net.ParseIP("192.168.1.60")
	if _, err := RemoteAddressInUseScript(ip, "enp1s0"); err != nil {
		t.Errorf("enp1s0 refused: %v", err)
	}
	for _, iface := range []string{"", "eth0;reboot", "eth0 $(id)", "averyveryverylongname0"} {
		if _, err := RemoteAddressInUseScript(ip, iface); err == nil {
			t.Errorf("%q accepted", iface)
		}
	}
	if _, err := RemoteAddressInUseScript(net.ParseIP("fe80::1"), "enp1s0"); err == nil {
		t.Errorf("IPv6 address accepted")
	}
}

func TestNeighInUseNeedsALinkAddress(t *testing.T) {
	if !NeighInUse("192.168.1.50 dev enp1s0 lladdr 52:54:00:12:34:56 REACHABLE\n") {
		t.Errorf("reachable neighbour not seen as in use")
	}
	for _, out := range []string{"", "192.168.1.60 dev enp1s0 FAILED\n", "192.168.1.60 dev enp1s0 INCOMPLETE\n"} {
		if NeighInUse(out) {
			t.Errorf("%q seen as in use", out)
		}
	}
}

func TestFindUplinkTakesTheMostSpecificNetwork(t *testing.T) {
	var ifaces []Iface
	for name, cidr := range map[string]string{"eth0": "10.0.0.5/8", "eth1": "10.20.0.5/24", "eth2": "10.20.0.6/16"} {
		ip, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		ifaces = append(ifaces, Iface{Name: name, Addr: ip, Net: n})
	}
	up, err := FindUplink(net.ParseIP("10.20.0.50"), net.ParseIP("10.20.0.1"), ifaces)
	if err != nil || up.Iface != "eth1" {
		t.Errorf("FindUplink = %+v, %v; want eth1", up, err)
	}
}

// fakeTool puts a shell script named name first in PATH.
func fakeTool(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestAddressInUseWaitsForAnOldEntryToBeChecked(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	fakeTool(t, dir, "sleep", "")
	fakeTool(t, dir, "ping", "exit 1")
	// The owner is gone: STALE from before, then checked, then FAILED.
	fakeTool(t, dir, "ip", `echo x >> `+dir+`/n; case $(wc -l < `+dir+`/n) in 1) echo "lladdr aa STALE";; 2) echo "lladdr aa PROBE";; *) echo "FAILED";; esac`)
	if AddressInUse(net.ParseIP("192.168.1.50"), "enp1s0") {
		t.Errorf("an address whose owner is gone counts as used")
	}
	fakeTool(t, dir, "ip", `echo "lladdr aa REACHABLE"`)
	if !AddressInUse(net.ParseIP("192.168.1.50"), "enp1s0") {
		t.Errorf("an owner that drops pings went unnoticed")
	}
	fakeTool(t, dir, "ip", "")
	fakeTool(t, dir, "ping", "exit 0")
	if !AddressInUse(net.ParseIP("192.168.1.50"), "enp1s0") {
		t.Errorf("an owner that answers pings went unnoticed")
	}
}
