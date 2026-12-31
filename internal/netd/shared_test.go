package netd

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dockerhv/internal/docker"
	"dockerhv/internal/host"
)

func labIfaces(t *testing.T) []host.Iface {
	t.Helper()
	_, n, err := net.ParseCIDR("192.168.1.0/24")
	if err != nil {
		t.Fatalf("ParseCIDR: %v", err)
	}
	return []host.Iface{{Name: "eth0", Addr: net.ParseIP("192.168.1.50").To4(), Net: n}}
}

func labVM(t *testing.T, name, ip string) Entry {
	return entry(t, name, ip, "192.168.1.1", "eth0", "192.168.1.0/24")
}

func TestSharedAddressIsRoutedLikeAVMsOwn(t *testing.T) {
	vms := []Entry{labVM(t, "SQL1", "192.168.1.39"), labVM(t, "SQL2", "192.168.1.40")}
	got := sharedEntries([]docker.SharedAddress{{IP: "192.168.1.42", VMs: []string{"SQL1", "SQL2"}}}, vms, labIfaces(t))
	if len(got) != 1 {
		t.Fatalf("got %d entries, want 1 for both VMs", len(got))
	}
	all := append(vms, got...)
	cmds, err := Plan(all, false, "dhv-routed", Owned{})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	for _, want := range []string{
		"ip -4 route replace 192.168.1.42 dev dhv-routed table main proto 211",
		"ip -4 rule add pref 7100 from 192.168.1.42 lookup 7101",
		"iptables -I DOCKER-USER -d 192.168.1.42/32 -i eth0 -o dhv-routed -m comment --comment godockerhv-netd -j ACCEPT",
	} {
		if !contains(joined(cmds), want) {
			t.Errorf("missing %q in\n%s", want, strings.Join(joined(cmds), "\n"))
		}
	}
	if want := "-A GODOCKERHV-LIP -s 192.168.1.42/32 -o eth0 -j RETURN"; !contains(ChainWanted(all, false, "dhv-routed"), want) {
		t.Errorf("missing %q in %v", want, ChainWanted(all, false, "dhv-routed"))
	}
}

func TestSharedAddressSurvivesOneVMStopping(t *testing.T) {
	shared := []docker.SharedAddress{{IP: "192.168.1.42", VMs: []string{"SQL1", "SQL2"}}}
	if got := sharedEntries(shared, []Entry{labVM(t, "SQL2", "192.168.1.40")}, labIfaces(t)); len(got) != 1 {
		t.Errorf("got %d entries with one VM running, want 1", len(got))
	}
	if got := sharedEntries(shared, []Entry{labVM(t, "OTHER", "192.168.1.60")}, labIfaces(t)); len(got) != 0 {
		t.Errorf("got %v with none of its VMs running, want nothing", got)
	}
}

func TestSharedAddressNeverTakesAnotherOnesPlace(t *testing.T) {
	vms := []Entry{labVM(t, "SQL1", "192.168.1.39"), labVM(t, "SQL2", "192.168.1.40")}
	for _, ip := range []string{"192.168.1.40", "192.168.1.50", "192.168.1.1", "192.168.1.255", "10.9.9.9", "192.168.1.42/24"} {
		if got := sharedEntries([]docker.SharedAddress{{IP: ip, VMs: []string{"SQL1"}}}, vms, labIfaces(t)); len(got) != 0 {
			t.Errorf("%s: got %v, want it left out", ip, got)
		}
	}
}

func TestUpdateSharedReplacesByAddressAndKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	state, path := StatePath(dir), filepath.Join(dir, "shared.json")
	set := func(a docker.SharedAddress) {
		t.Helper()
		if err := updateShared(state, path, func(l []docker.SharedAddress) []docker.SharedAddress { return withShared(l, a) }); err != nil {
			t.Fatalf("updateShared: %v", err)
		}
	}
	set(docker.SharedAddress{IP: "192.168.1.42", VMs: []string{"SQL1"}})
	set(docker.SharedAddress{IP: "192.168.1.41", VMs: []string{"SQL1"}})
	set(docker.SharedAddress{IP: "192.168.1.42", Name: "listener", VMs: []string{"SQL1", "SQL2"}})
	list, err := loadShared(path)
	if err != nil {
		t.Fatalf("loadShared: %v", err)
	}
	if len(list) != 2 || list[0].IP != "192.168.1.41" || list[1].Name != "listener" || len(list[1].VMs) != 2 {
		t.Errorf("got %+v", list)
	}
	if got := withoutShared(list, "192.168.1.41"); len(got) != 1 || got[0].IP != "192.168.1.42" {
		t.Errorf("after removing .41: %+v", got)
	}
}

func TestUpdateSharedLeavesADamagedFileAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.json")
	if err := os.WriteFile(path, []byte("[{"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	err := updateShared(StatePath(dir), path, func(l []docker.SharedAddress) []docker.SharedAddress { return l })
	if err == nil {
		t.Errorf("a damaged list was accepted")
	}
	if b, _ := os.ReadFile(path); string(b) != "[{" {
		t.Errorf("the damaged list was overwritten with %q", b)
	}
}
