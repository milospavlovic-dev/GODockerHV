package vm

import (
	"strings"
	"testing"
)

func TestParseRemoteNetworksSkipsInvalidEntries(t *testing.T) {
	out := `[
  {"name": "k8s-dev", "mcast_addr": "239.77.0.1", "mcast_port": 7700},
  {"name": "bad;rm", "mcast_addr": "239.1.1.1", "mcast_port": 7701},
  {"name": "badaddr", "mcast_addr": "10.0.0.1; reboot", "mcast_port": 7702},
  {"name": "Docker", "builtin": true}
]`
	nets := parseRemoteNetworks(out)
	if len(nets) != 1 || nets[0].Name != "k8s-dev" || nets[0].McastAddr != "239.77.0.1" || nets[0].McastPort != 7700 {
		t.Errorf("got %+v, want only k8s-dev", nets)
	}
	if parseRemoteNetworks("") != nil || parseRemoteNetworks("not json") != nil {
		t.Errorf("empty or broken output should give no networks")
	}
}

func TestMergeNetworksAddsRemoteCustomBeforeBuiltins(t *testing.T) {
	base := []Network{
		{Name: "Docker", Builtin: true},
		{Name: "lab", McastAddr: "239.255.0.1", McastPort: 10000},
		{Name: LocalIPNetworkName, Builtin: true},
	}
	extra := []Network{
		{Name: "lab", McastAddr: "239.9.9.9", McastPort: 9999},
		{Name: "k8s-dev", McastAddr: "239.77.0.1", McastPort: 7700},
	}
	got := MergeNetworks(base, extra)
	var names []string
	for _, n := range got {
		names = append(names, n.Name)
	}
	if strings.Join(names, ",") != "Docker,lab,k8s-dev,"+LocalIPNetworkName {
		t.Errorf("order = %v", names)
	}
	if got[1].McastAddr != "239.255.0.1" {
		t.Errorf("this app's own network should win a name clash, got %+v", got[1])
	}
	if len(base) != 3 {
		t.Errorf("base was changed: %+v", base)
	}
}

func TestCheckNetworkKnownRefusesUnknownCustomNetwork(t *testing.T) {
	nets := []Network{{Name: "Docker", Builtin: true}, {Name: "lab", McastAddr: "239.255.0.1", McastPort: 10000}}
	for _, ok := range []string{"", "Docker", "lab"} {
		if err := CheckNetworkKnown(nets, ok, "server"); err != nil {
			t.Errorf("%q: unexpected error %v", ok, err)
		}
	}
	if err := CheckNetworkKnown(nets, "k8s-dev", "server"); err == nil {
		t.Errorf("unknown network k8s-dev was accepted")
	}
}

func TestParseRemoteAppReadsServicePort(t *testing.T) {
	if got := parseRemoteApp("v1.18.0\nservice 7070\n"); got != (RemoteApp{Version: "v1.18.0", Port: 7070}) {
		t.Errorf("service host = %+v", got)
	}
	if got := parseRemoteApp("v1.18.0\n"); got != (RemoteApp{Version: "v1.18.0"}) {
		t.Errorf("desktop-only host = %+v", got)
	}
	if got := parseRemoteApp("v1.18.0\nservice 99999\n"); got.Port != 0 {
		t.Errorf("out-of-range port accepted: %+v", got)
	}
	if got := parseRemoteApp("<html>\nservice 7070\n"); got != (RemoteApp{}) {
		t.Errorf("garbage version accepted: %+v", got)
	}
}
