package web

import (
	"errors"
	"testing"

	"dockerhv/internal/docker"
	"dockerhv/internal/k8s"
	"dockerhv/internal/vm"
)

func TestParseClusterStateCountsUserPodsOnly(t *testing.T) {
	out := "dev-server   True    v1.37.3+k3s1\ndev-agent1   Unknown v1.37.3+k3s1\n---\n" +
		"default      Running\ndefault      Running\ndefault      Pending\nkube-system  Running\nkube-system  Failed\ndefault Succeeded\n"
	st := parseClusterState(out)
	if st.Nodes["dev-server"] != "Ready" || st.Nodes["dev-agent1"] != "NotReady" {
		t.Errorf("nodes = %v", st.Nodes)
	}
	if st.Version != "v1.37.3+k3s1" {
		t.Errorf("version = %q", st.Version)
	}
	if st.PodsRunning != 2 || st.PodsOther["Pending"] != 1 || len(st.PodsOther) != 1 {
		t.Errorf("pods running %d, other %v", st.PodsRunning, st.PodsOther)
	}
}

func TestParseClusterStateNamesEachVersionOnceDuringAnUpgrade(t *testing.T) {
	out := "dev-server True v1.35.0+k3s1\ndev-agent1 True v1.34.2+k3s1\ndev-agent2 True v1.34.2+k3s1\n---\n"
	if st := parseClusterState(out); st.Version != "v1.35.0+k3s1, v1.34.2+k3s1" {
		t.Errorf("version = %q", st.Version)
	}
}

func TestClusterAutostartOrderPutsServerFirstAfterOthers(t *testing.T) {
	vms := []docker.VM{
		{Name: "WIN1101", AutostartOrder: 2, AutostartDelay: 0},
		{Name: "DEB01", AutostartOrder: 1, AutostartDelay: 60},
		{Name: "dev-agent1"},
		{Name: "dev-server"},
		{Name: "other"},
	}
	members := []clusterVM{
		{n: k8s.Node{VM: "dev-agent1", Role: k8s.RoleAgent}},
		{n: k8s.Node{VM: "dev-server", Role: k8s.RoleServer}},
	}
	got := clusterAutostartOrder(vms, members, true)
	want := map[string][2]int{"DEB01": {1, 60}, "WIN1101": {2, 0}, "dev-server": {3, 60}, "dev-agent1": {4, 0}}
	if len(got) != len(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	vms[2].AutostartOrder, vms[3].AutostartOrder = 4, 3
	off := clusterAutostartOrder(vms, members, false)
	if off["dev-server"] != [2]int{0, 0} || off["dev-agent1"] != [2]int{0, 0} || off["WIN1101"] != [2]int{2, 0} {
		t.Errorf("off = %v", off)
	}
}

func TestFreeSubnetSkipsOtherAppsClusters(t *testing.T) {
	list := []*k8s.Cluster{{Nodes: []k8s.Node{{Address: "10.77.0.11"}}}}
	nets := []vm.Network{{Name: "k8s-other", McastAddr: "239.77.1.1"}, {Name: "lab", McastAddr: "230.0.0.1"}}
	if got, err := freeSubnet(list, nets); err != nil || got != 2 {
		t.Errorf("freeSubnet = %d, %v; want 2", got, err)
	}
}

func TestRefusedClusterJobGivesBackTheLastOutcome(t *testing.T) {
	var j clusterJobs
	j.begin("dev")
	j.end("dev", errors.New("disk full"))
	if !j.begin("dev") || j.begin("dev") {
		t.Fatal("one job at a time")
	}
	j.cancel("dev")
	if got := j.get("dev"); got == nil || got.Running || got.Error != "disk full" {
		t.Errorf("after a refused job: %+v", got)
	}
	j.begin("new")
	j.cancel("new")
	if got := j.get("new"); got != nil {
		t.Errorf("a refused first job stays: %+v", got)
	}
}
