package k8s

import "testing"

func TestParseRemoteKeepsOnlyValidClusters(t *testing.T) {
	good := `{"name":"dev","nodes":[{"vm":"dev-server","host":"This machine","role":"server"},{"vm":"dev-agent1","host":"This machine","role":"agent"}]}`
	badVM := `{"name":"x","nodes":[{"vm":"a;b","role":"server"}]}`
	noServer := `{"name":"y","nodes":[{"vm":"y-agent1","role":"agent"}]}`
	out := good + "\n\x1e\n" + badVM + "\n\x1e\n" + noServer + "\n\x1e\n" + "not json" + "\n\x1e\n"
	list := parseRemote(out)
	if len(list) != 1 || list[0].Name != "dev" || len(list[0].Nodes) != 2 {
		t.Fatalf("got %+v, want only dev", list)
	}
	if list[0].Server().VM != "dev-server" {
		t.Errorf("server = %q", list[0].Server().VM)
	}
	if parseRemote("") != nil {
		t.Errorf("no output should give no clusters")
	}
}
