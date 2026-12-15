package vm

import (
	"testing"

	"dockerhv/internal/docker"
)

func TestStackNamesAndFoldersAreShellSafe(t *testing.T) {
	for _, ok := range []string{"gitea", "my_app-2", "0x"} {
		if err := ValidateStackName(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Gitea", "-x", "a b", "a'b", "a/b", ".."} {
		if ValidateStackName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := ValidateStacksDir("/srv/DockerStacks"); err != nil {
		t.Errorf("plain folder refused: %v", err)
	}
	for _, bad := range []string{"/", "relative", "/a/../b", "/a b", "/a'b", "/a/"} {
		if ValidateStacksDir(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStackNetConfForwardsPortsAndSearchesNetworks(t *testing.T) {
	links := []docker.StackLink{{Stack: "erp", Network: "erp_default"}, {Stack: "web", Network: "web_front"}}
	got := StackNetConf(links, []int{8080, 1433})
	want := ",hostfwd=tcp:0.0.0.0:1433-:1433,hostfwd=tcp:0.0.0.0:8080-:8080,dnssearch=erp_default,dnssearch=web_front"
	if got != want {
		t.Errorf("StackNetConf = %q, want %q", got, want)
	}
	if StackNetConf(nil, nil) != "" {
		t.Errorf("no stacks should give an empty conf")
	}
}

func TestStackLinksRefuseNamesUnsafeForQEMU(t *testing.T) {
	for _, bad := range []string{"a,restrict=off", "a b", "a$(x)", "", "-x"} {
		if ValidateStackLinks([]docker.StackLink{{Stack: "erp", Network: bad}}) == nil {
			t.Errorf("network %q accepted", bad)
		}
	}
	if ValidateStackLinks([]docker.StackLink{{Stack: "Erp,x", Network: "erp_default"}}) == nil {
		t.Errorf("bad stack name accepted")
	}
	twice := []docker.StackLink{{Stack: "erp", Network: "erp_default"}, {Stack: "erp", Network: "erp_default"}}
	if ValidateStackLinks(twice) == nil {
		t.Errorf("the same network twice accepted")
	}
	if err := ValidateStackLinks([]docker.StackLink{{Stack: "erp", Network: "erp_default"}}); err != nil {
		t.Errorf("good link refused: %v", err)
	}
}

func TestStackPortsRefuseReservedAndOutOfRange(t *testing.T) {
	for _, bad := range [][]int{{22}, {3389}, {5900}, {8006}, {0}, {65536}, {80, 80}} {
		if ValidateStackPorts(bad) == nil {
			t.Errorf("ports %v accepted", bad)
		}
	}
	if err := ValidateStackPorts([]int{80, 1433, 5432}); err != nil {
		t.Errorf("good ports refused: %v", err)
	}
}

func TestLocalIPVMCannotJoinAStack(t *testing.T) {
	req := CreateRequest{Name: "vm1", DiskSize: "20G", Cores: 1, Threads: 1, RAMGB: 1,
		Network: LocalIPNetworkName, LocalIPs: []LocalIP{{IP: "192.168.1.50", Gateway: "192.168.1.1"}},
		StackLinks: []docker.StackLink{{Stack: "erp", Network: "erp_default"}}}
	if ValidateCreateRequest(req) == nil {
		t.Errorf("a Local IP VM on a stack network was accepted")
	}
	req.Network = "Docker"
	if err := ValidateCreateRequest(req); err != nil {
		t.Errorf("a Docker VM on a stack network was refused: %v", err)
	}
}
