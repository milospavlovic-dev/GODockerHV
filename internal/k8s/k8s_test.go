package k8s

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testCluster(t *testing.T) *Cluster {
	t.Helper()
	priv, pub, err := NewKeyPair("dev@test")
	if err != nil {
		t.Fatalf("NewKeyPair: %v", err)
	}
	tok, err := NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	return &Cluster{
		Name: "dev", Image: "debian-13", Version: "v1.37.3+k3s1", User: "dev", Token: tok,
		SSHKey: priv, SSHPub: pub,
		Nodes: []Node{
			{VM: "dev-server", Role: RoleServer, Address: "10.77.0.11"},
			{VM: "dev-agent1", Role: RoleAgent, Address: "10.77.0.12"},
		},
	}
}

func TestClusterFileIsPrivateAndRoundTrips(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	c := testCluster(t)
	if err := Save(cfg, c); err != nil {
		t.Fatalf("Save: %v", err)
	}
	st, err := os.Stat(filepath.Join(Dir(cfg), "dev.json"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("cluster file mode = %v, want 0600", st.Mode().Perm())
	}
	list, err := List(cfg)
	if err != nil || len(list) != 1 || list[0].Token != c.Token {
		t.Errorf("List = %v, %v", list, err)
	}
	if err := Remove(cfg, "dev"); err != nil {
		t.Errorf("Remove: %v", err)
	}
}

func TestInstallCommandAgentJoinsServer(t *testing.T) {
	c := testCluster(t)
	srv, err := InstallCommand(c, c.Nodes[0], "net1", []string{"127.0.0.1", "labserver.local"})
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	for _, want := range []string{"INSTALL_K3S_VERSION='v1.37.3+k3s1'", " server ", "--node-ip 10.77.0.11", "--flannel-iface net1", "--tls-san labserver.local"} {
		if !strings.Contains(srv, want) {
			t.Errorf("server command lacks %q: %s", want, srv)
		}
	}
	agent, err := InstallCommand(c, c.Nodes[1], "net1", nil)
	if err != nil {
		t.Fatalf("agent: %v", err)
	}
	if !strings.Contains(agent, "K3S_URL='https://10.77.0.11:6443'") || !strings.Contains(agent, " agent ") {
		t.Errorf("agent command does not join the server: %s", agent)
	}
}

func TestInstallCommandRefusesInjection(t *testing.T) {
	c := testCluster(t)
	if _, err := InstallCommand(c, c.Nodes[0], "net1", []string{"x; rm -rf /"}); err == nil {
		t.Errorf("a shell-breaking certificate name was accepted")
	}
	c.Version = "v1.37.3+k3s1'; reboot; '"
	if _, err := InstallCommand(c, c.Nodes[0], "net1", nil); err == nil {
		t.Errorf("a shell-breaking version was accepted")
	}
}

func TestKubeconfigUsesReachableServerAndClusterName(t *testing.T) {
	c := testCluster(t)
	c.Kubeconfig = "apiVersion: v1\nclusters:\n- cluster:\n    certificate-authority-data: X\n    server: https://127.0.0.1:6443\n  name: default\ncontexts:\n- context:\n    cluster: default\n    user: default\n  name: default\ncurrent-context: default\nkind: Config\nusers:\n- name: default\n  user:\n    client-certificate-data: Y\n"
	got, err := Kubeconfig(c, "https://192.168.1.7:16443")
	if err != nil {
		t.Fatalf("Kubeconfig: %v", err)
	}
	if strings.Contains(got, "default") || strings.Contains(got, "127.0.0.1") {
		t.Errorf("kubeconfig still names default or 127.0.0.1:\n%s", got)
	}
	if !strings.Contains(got, "server: https://192.168.1.7:16443") || !strings.Contains(got, "current-context: dev") {
		t.Errorf("unexpected kubeconfig:\n%s", got)
	}
}

func TestInstallCommandStopsWhenTheDownloadNeverWorked(t *testing.T) {
	c := testCluster(t)
	cmd, err := InstallCommand(c, c.Nodes[0], "net1", nil)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if !strings.Contains(cmd, "done; [ -s /root/k3s-install.sh ] && ") {
		t.Errorf("the install runs even when every download failed: %s", cmd)
	}
}
