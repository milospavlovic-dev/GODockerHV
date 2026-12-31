package docker

import (
	"strings"
	"testing"
)

func TestRemoteDetailsScriptSkipsOddPaths(t *testing.T) {
	vms := []VM{
		{Name: "DEB01", diskDir: "/home/u/disks/DEB01"},
		{Name: "BAD", diskDir: "/home/u/disks/x'; reboot; '"},
		{Name: "UP", diskDir: "/home/u/../etc"},
		{Name: "a b", diskDir: "/home/u/disks/ab"},
		{Name: "NODIR"},
	}
	script := remoteDetailsScript(vms)
	if !strings.Contains(script, "'/home/u/disks/DEB01'/vm.json") {
		t.Errorf("DEB01 missing from %q", script)
	}
	for _, bad := range []string{"reboot", "/etc", "a b", "NODIR"} {
		if strings.Contains(script, bad) {
			t.Errorf("%q reached the script: %q", bad, script)
		}
	}
	if remoteDetailsScript([]VM{{Name: "NODIR"}}) != "" {
		t.Errorf("a script with no VMs to read")
	}
}

func TestApplyRemoteDetailsFillsAllocationAndNetwork(t *testing.T) {
	vms := []VM{{Name: "DEB01"}, {Name: "WIN1101"}}
	out := "\x01DEB01\n" + `{"cores":4,"threads":2,"ram_gb":8,"disk_size":"64G","extra_disk_sizes":["10G"],"network":"Local IP"}` +
		"\n\x02" + "1073741824 /d/DEB01/DEB01.qcow2\n2097152 /d/DEB01/DEB01-data1.qcow2\n" +
		"\x01WIN1101\n\x02"
	applyRemoteDetails(out, vms)
	d := vms[0]
	if d.Cores != 4 || d.Threads != 2 || d.RAMAllocMB != 8*1024 || d.Network != "Local IP" {
		t.Errorf("DEB01 got %+v", d)
	}
	if len(d.Disks) != 2 || d.Disks[0].UsedMB != 1024 || d.Disks[0].AllocMB != 64*1024 || d.Disks[1].UsedMB != 2 {
		t.Errorf("DEB01 disks %+v", d.Disks)
	}
	if vms[1].Cores != 0 || vms[1].Network != "" {
		t.Errorf("WIN1101 without vm.json got %+v", vms[1])
	}
}

func TestRemoteExistsTakesOnlyAClearAnswer(t *testing.T) {
	if ok, err := parseExists("x", "yes\n"); !ok || err != nil {
		t.Errorf("yes: got %v, %v", ok, err)
	}
	if ok, err := parseExists("x", "no\n"); ok || err != nil {
		t.Errorf("no: got %v, %v", ok, err)
	}
	if _, err := parseExists("x", ""); err == nil {
		t.Errorf("an empty answer reads as an answer")
	}
}
