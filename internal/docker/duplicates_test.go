package docker

import "testing"

func TestClashOnlyForRunningSameLocalIPOrLANMAC(t *testing.T) {
	target := VMIdentity{Name: "DEB02", LocalIP: "192.168.1.60"}
	if why := Clash(target, VMIdentity{Name: "DEB01", Running: true, LocalIP: "192.168.1.60"}); why == "" {
		t.Errorf("same Local IP, running: no clash")
	}
	if why := Clash(target, VMIdentity{Name: "DEB01", LocalIP: "192.168.1.60"}); why != "" {
		t.Errorf("same Local IP, stopped: clash %q", why)
	}
	if why := Clash(target, VMIdentity{Name: "DEB01", Running: true, LocalIP: "192.168.1.61"}); why != "" {
		t.Errorf("other Local IP: clash %q", why)
	}
	lan := VMIdentity{Name: "W2", LANMAC: "52:54:00:aa:bb:cc"}
	if why := Clash(lan, VMIdentity{Name: "W1", Running: true, LANMAC: "52:54:00:aa:bb:cc"}); why == "" {
		t.Errorf("same LAN MAC, running: no clash")
	}
	if why := Clash(VMIdentity{Name: "N2"}, VMIdentity{Name: "N1", Running: true}); why != "" {
		t.Errorf("two NAT VMs: clash %q", why)
	}
}

func TestFindIdentityTakesStoppedLANMACFromVMJSON(t *testing.T) {
	ids := []VMIdentity{{Name: "W2", OnLAN: true}, {Name: "N1", LocalIP: "10.0.0.5"}}
	got, ok := FindIdentity(ids, "W2", "52:54:00:AA:BB:CC")
	if !ok || got.LANMAC != "52:54:00:aa:bb:cc" {
		t.Errorf("FindIdentity = %+v, %v", got, ok)
	}
	if got, _ := FindIdentity(ids, "N1", "52:54:00:aa:bb:cc"); got.LANMAC != "" {
		t.Errorf("a VM off the local network got a LAN MAC: %+v", got)
	}
}
