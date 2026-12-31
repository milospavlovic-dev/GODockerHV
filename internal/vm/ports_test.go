package vm

import (
	"net"
	"testing"
)

func TestFreePortSkipsPortsOfAnyKind(t *testing.T) {
	// 3390 is one VM's RDP port, 3391 another's SSH port.
	if p, err := freePort(map[uint16]bool{3390: true, 3391: true}, 3390, false); err != nil || p != 3392 {
		t.Errorf("freePort = %d, %v; want 3392", p, err)
	}
	if _, err := freePort(map[uint16]bool{65535: true}, 65535, false); err == nil {
		t.Errorf("no port left was not reported")
	}
}

func TestFreePortLooksAtThisMachineOnlyForIt(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := uint16(ln.Addr().(*net.TCPAddr).Port)
	if p, err := freePort(nil, busy, false); err != nil || p != busy {
		t.Errorf("on another host: %d, %v; want %d", p, err, busy)
	}
	if p, err := freePort(nil, busy, true); err != nil || p == busy {
		t.Errorf("on this machine: %d, %v; a program listens there", p, err)
	}
}

func TestStackPortsRefuseTheClusterAPI(t *testing.T) {
	req := CreateRequest{Name: "node", OSType: "Linux", DiskSize: "10G", Cores: 1, Threads: 1, RAMGB: 1, StackPorts: []int{6443}}
	if err := ValidateCreateRequest(req); err != nil {
		t.Fatalf("a VM without the API: %v", err)
	}
	req.PortK8sAPI = 6444
	if err := ValidateCreateRequest(req); err == nil {
		t.Errorf("6443 accepted next to the cluster's API")
	}
}

func TestFolderChecksRefuseTheRoot(t *testing.T) {
	for _, dir := range []string{"/", "//", "/.", "/./"} {
		if ValidateBackupDir(dir) == nil || ValidateStacksDir(dir) == nil {
			t.Errorf("%q accepted", dir)
		}
	}
}

func TestRemoveTreeNeedsAKnownPlace(t *testing.T) {
	// Without a root the path would be relative to where the app runs.
	if err := removeTree(t.Context(), nil, Node{}, "", "web"); err == nil {
		t.Errorf("an unset folder was accepted")
	}
}
