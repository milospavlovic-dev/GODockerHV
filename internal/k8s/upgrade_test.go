package k8s

import (
	"slices"
	"strings"
	"testing"
)

func TestNextVersionsOffersNewestPatchAndNextMinorOnly(t *testing.T) {
	channels := map[string]string{
		"stable": "v1.34.2+k3s1", "latest": "v1.35.0+k3s1",
		"v1.33": "v1.33.6+k3s1", "v1.34": "v1.34.2+k3s1", "v1.35": "v1.35.0+k3s1",
	}
	got := NextVersions("v1.33.4+k3s1", channels)
	if want := []string{"v1.33.6+k3s1", "v1.34.2+k3s1"}; !slices.Equal(got, want) {
		t.Errorf("from v1.33.4: got %v, want %v", got, want)
	}
	if got := NextVersions("v1.35.0+k3s1", channels); len(got) != 0 {
		t.Errorf("on the newest: got %v, want nothing", got)
	}
	if got := NextVersions("v1.34.2+k3s1", channels); !slices.Equal(got, []string{"v1.35.0+k3s1"}) {
		t.Errorf("from v1.34.2: got %v", got)
	}
	if got := NextVersions("v1.34.2+k3s2", map[string]string{"v1.34": "v1.34.2+k3s1"}); len(got) != 0 {
		t.Errorf("an older k3s build was offered: %v", got)
	}
	if got := NextVersions("garbage", channels); got != nil {
		t.Errorf("a bad current version gave %v", got)
	}
}

func TestUpgradeCommandChecksTheVersionAndRestartsTheRightUnit(t *testing.T) {
	if _, err := UpgradeCommand(Node{Role: RoleServer}, "v1.34.2+k3s1; rm -rf /"); err == nil {
		t.Errorf("a version with a shell command was accepted")
	}
	srv, err := UpgradeCommand(Node{Role: RoleServer}, "v1.34.2+k3s1")
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if !strings.Contains(srv, "download/v1.34.2%2Bk3s1/k3s'") || !strings.Contains(srv, "systemctl restart k3s ||") {
		t.Errorf("server command: %s", srv)
	}
	if !strings.Contains(srv, "sha256sum -c") {
		t.Errorf("the binary is not checked: %s", srv)
	}
	agent, _ := UpgradeCommand(Node{Role: RoleAgent}, "v1.34.2+k3s1")
	if !strings.Contains(agent, "systemctl restart k3s-agent ||") {
		t.Errorf("agent command: %s", agent)
	}
}

func TestNextAgentNameAndAddressFillAfterTheExistingNodes(t *testing.T) {
	c := &Cluster{Name: "dev", Nodes: []Node{
		{VM: "dev-server", Address: "10.77.0.11"},
		{VM: "dev-agent2", Address: "10.77.0.13"},
		{VM: "dev-agent1", Address: "10.77.0.12"},
	}}
	if got := NextAgentName(c); got != "dev-agent3" {
		t.Errorf("name: got %s", got)
	}
	if got := NextAddress(c); got != "10.77.0.14" {
		t.Errorf("address: got %s", got)
	}
	c.Nodes = c.Nodes[:2]
	if got := NextAgentName(c); got != "dev-agent1" {
		t.Errorf("a removed agent's name is not reused: got %s", got)
	}
	c.Nodes = []Node{{VM: "x", Address: "192.168.1.254"}}
	if got := NextAddress(c); got != "" {
		t.Errorf("past .254: got %s", got)
	}
}

func TestSnapshotNameIsAValidName(t *testing.T) {
	if got := SnapshotName("v1.33.6+k3s1"); got != "k3s-v1.33.6-k3s1" {
		t.Errorf("got %s", got)
	}
}
