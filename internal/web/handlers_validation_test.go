package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// newTestServer builds a Server against the real local Docker daemon (a
// hard dependency of this whole app, always available in this project's
// dev environment) — every per-VM handler now resolves which node a VM is
// on via resolveVMNode, which makes a real ContainerInspect call even for
// a name that doesn't exist (a fast, harmless 404 from the daemon, not a
// side effect), so a nil *client.Client would panic the moment any of
// these handlers got past their own input validation.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	cli, err := docker.NewClient()
	if err != nil {
		t.Fatalf("docker.NewClient(): %v", err)
	}
	dir := t.TempDir()
	return New(cli, filepath.Join(dir, "vms"), filepath.Join(dir, "config.json"), filepath.Join(dir, "templates"), "v9.9-test")
}

// newTestServerWithConfig is newTestServer but against a pre-existing
// configPath (some tests write their own config.json/vm.json fixtures
// under dir before constructing the server).
func newTestServerWithConfig(t *testing.T, dir, configPath string) *Server {
	t.Helper()
	cli, err := docker.NewClient()
	if err != nil {
		t.Fatalf("docker.NewClient(): %v", err)
	}
	return New(cli, filepath.Join(dir, "vms"), configPath, filepath.Join(dir, "templates"), "v9.9-test")
}

func doRequest(s *Server, method, path string, body any) *httptest.ResponseRecorder {
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("X-Dockerhv-Request", "1")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

// TestHandleCreateVMRejectsInjection locks in the two security-review fixes
// for handleCreateVM: every CreateRequest field that reaches start.sh
// unescaped must be rejected at the API boundary before vm.Create ever runs.
func TestHandleCreateVMRejectsInjection(t *testing.T) {
	base := map[string]any{
		"os_type": "Linux", "name": "testvm", "disk_size": "20G",
		"cores": 1, "threads": 1, "ram_gb": 1,
	}
	cases := []struct {
		name  string
		field string
		value any
	}{
		{"malicious name", "name", "../../etc/passwd"},
		{"malicious disk_size", "disk_size", "10G; touch /tmp/pwned #"},
		{"malicious extra_disk_sizes", "extra_disk_sizes", []string{"5G; rm -rf /"}},
		{"malicious iso_files", "iso_files", []string{"../../etc/passwd"}},
		{"malicious uuid", "uuid", "not-a-uuid; rm -rf /"},
		{"malicious network_mac", "network_mac", "not-a-mac; rm -rf /"},
	}

	s := newTestServer(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := map[string]any{}
			for k, v := range base {
				body[k] = v
			}
			body[c.field] = c.value

			rec := doRequest(s, http.MethodPost, "/api/vms", body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHandleModifyVMRejectsInvalidName(t *testing.T) {
	// A "../" name is neutralized one layer up: http.ServeMux cleans dot
	// segments and 301-redirects before a pattern is even matched, so it
	// never reaches our handler at all — vm.ValidateName is the backstop
	// for names that don't contain a path separator but still aren't safe.
	s := newTestServer(t)
	rec := doRequest(s, http.MethodPost, "/api/vms/bad;name/modify", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

// TestHandleModifyVMRejectsInjectionInBody sets up a real vm.json on disk
// (LoadMeta succeeds, no Docker call needed yet) so it can exercise the
// extra_disk_sizes/iso_files validation that lives after that load —
// exactly the code path the second security-review round found missing
// iso_files coverage in.
func TestHandleModifyVMRejectsInjectionInBody(t *testing.T) {
	dir := t.TempDir()
	disksRoot := filepath.Join(dir, "disks")
	isoRepo := filepath.Join(dir, "isos")
	for _, d := range []string{disksRoot, isoRepo, filepath.Join(disksRoot, "testvm")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := vm.Config{DisksRoot: disksRoot, ISORepo: isoRepo}
	cfgBytes, _ := json.Marshal(cfg)
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	req := vm.CreateRequest{OSType: "Linux", Name: "testvm", DiskSize: "20G", Cores: 1, Threads: 1, RAMGB: 1}
	reqBytes, _ := json.Marshal(req)
	if err := os.WriteFile(filepath.Join(disksRoot, "testvm", "vm.json"), reqBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	s := newTestServerWithConfig(t, dir, configPath)

	rec := doRequest(s, http.MethodPost, "/api/vms/testvm/modify", map[string]any{
		"cores": 1, "threads": 1, "ram_gb": 1,
		"extra_disk_sizes": []string{"5G; rm -rf /"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malicious extra_disk_sizes: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/vms/testvm/modify", map[string]any{
		"cores": 1, "threads": 1, "ram_gb": 1,
		"iso_files": []string{"../../etc/passwd"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malicious iso_files: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/vms/testvm/modify", map[string]any{
		"cores": 0, "threads": 1, "ram_gb": 1,
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("zero cores: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDeleteVMRejectsInvalidName(t *testing.T) {
	s := newTestServer(t)
	rec := doRequest(s, http.MethodDelete, "/api/vms/bad;name", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleSetVMNetworkRejectsInvalidName(t *testing.T) {
	s := newTestServer(t)
	rec := doRequest(s, http.MethodPost, "/api/vms/bad;name/network", map[string]any{"network": "Docker"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleRecreateVMRejectsInvalidName(t *testing.T) {
	s := newTestServer(t)
	rec := doRequest(s, http.MethodPost, "/api/vms/bad;name/recreate", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

// TestHandleGetVNCPassword covers what's reachable without a real
// container: handleGetVNCPassword now resolves a VM's node via
// resolveVMNode first (a real ContainerInspect call, needed since a
// non-local VM's password file lives on a different machine entirely),
// so a genuine "password exists and is returned" case needs an actual
// running container, so it is checked live, not in a unit test.
func TestHandleGetVNCPassword(t *testing.T) {
	s := newTestServer(t)

	// No such container -> 404, not a panic/500.
	rec := doRequest(s, http.MethodGet, "/api/vms/testvm-does-not-exist/vnc-password", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("nonexistent VM: status = %d, want 404; body: %s", rec.Code, rec.Body.String())
	}

	// Path traversal / injection in the name must still be rejected.
	rec = doRequest(s, http.MethodGet, "/api/vms/bad;name/vnc-password", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malicious name: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleCreateNetworkValidation(t *testing.T) {
	s := newTestServer(t)

	rec := doRequest(s, http.MethodPost, "/api/networks", map[string]any{
		"name": "bad;name", "mcast_addr": "239.1.1.1", "mcast_port": 5000,
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malicious name: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/networks", map[string]any{
		"name": "mynet", "mcast_addr": "192.168.1.1", "mcast_port": 5000,
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("non-multicast addr: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/networks", map[string]any{
		"name": "mynet", "mcast_addr": "239.1.1.1", "mcast_port": 5000,
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid network: status = %d, want 204; body: %s", rec.Code, rec.Body.String())
	}

	// Duplicate name now rejected by the pre-existing-name check.
	rec = doRequest(s, http.MethodPost, "/api/networks", map[string]any{
		"name": "mynet", "mcast_addr": "239.1.1.2", "mcast_port": 5001,
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("duplicate name: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

// TestHandleCreateNodeValidation only exercises rejection paths that never
// reach s.clients.Get (which would try a real SSH dial) — validation runs
// before that call, same ordering guarantee relied on elsewhere in this
// file. A "valid host actually connects" case needs a real reachable SSH
// host and isn't a unit test's job.
func TestHandleCreateNodeValidation(t *testing.T) {
	s := newTestServer(t)

	rec := doRequest(s, http.MethodPost, "/api/nodes", map[string]any{
		"name": "bad;name", "ssh_host": "user@host", "disks_root": "/d", "iso_repo": "/i", "vms_dir": "/v",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malicious name: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/nodes", map[string]any{
		"name": "labserver", "ssh_host": "host; rm -rf /", "disks_root": "/d", "iso_repo": "/i", "vms_dir": "/v",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malicious ssh_host: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/nodes", map[string]any{
		"name": "This machine", "ssh_host": "user@host", "disks_root": "/d", "iso_repo": "/i", "vms_dir": "/v",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("reserved name: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/nodes", map[string]any{"name": "labserver"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing fields: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleListAndDeleteNodes(t *testing.T) {
	s := newTestServer(t)

	rec := doRequest(s, http.MethodGet, "/api/nodes", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var nodes []vm.Node
	if err := json.Unmarshal(rec.Body.Bytes(), &nodes); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Name != vm.LocalNodeName {
		t.Errorf("nodes = %+v, want just the synthesized local node", nodes)
	}

	rec = doRequest(s, http.MethodDelete, "/api/nodes/"+url.PathEscape(vm.LocalNodeName), nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("deleting the local node: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodDelete, "/api/nodes/nonexistent", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("deleting an unknown node: status = %d, want 404; body: %s", rec.Code, rec.Body.String())
	}

	// Sanity: the local node's password is never present to begin with, so
	// this also implicitly confirms sanitizeNodesForResponse doesn't choke
	// on an already-empty Password.
	if nodes[0].Password != "" {
		t.Errorf("local node Password = %q, want empty", nodes[0].Password)
	}
}

func TestHandleUpdateNodeValidation(t *testing.T) {
	s := newTestServer(t)

	rec := doRequest(s, http.MethodPost, "/api/nodes/nonexistent", map[string]any{"disks_root": "/d"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown node: status = %d, want 404; body: %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(s, http.MethodPost, "/api/nodes/"+url.PathEscape(vm.LocalNodeName), map[string]any{"disks_root": "/d"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("updating the local node: status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleCreateSnapshotRejectsNamesQemuImgCannotListBack(t *testing.T) {
	s := newTestServer(t)
	for _, snap := range []string{"before update", "-a", "a/b", "x;id"} {
		rec := doRequest(s, http.MethodPost, "/api/vms/vm1/snapshots", map[string]any{"name": snap})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("snapshot name %q: status = %d, want 400; body: %s", snap, rec.Code, rec.Body.String())
		}
	}
}

func TestIndexShowsAppVersion(t *testing.T) {
	s := newTestServer(t)
	rec := doRequest(s, http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(">v9.9-test<")) {
		t.Errorf("index page does not show the app version v9.9-test")
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("%APP_VERSION%")) {
		t.Errorf("index page still contains the %%APP_VERSION%% placeholder")
	}
}
