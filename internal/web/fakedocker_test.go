package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/vm"
)

// fakeDocker is a Docker daemon that only knows VM containers by name, for
// what must not touch this machine's own.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]string // name -> what it is, to tell an old one from a new one
	refuse     string            // the answer to a create, "" = it works
	keep       string            // a container that can't be removed
	running    string            // a container that runs
	calls      []string
}

func newFakeDocker(t *testing.T, names ...string) (*fakeDocker, *client.Client) {
	t.Helper()
	f := &fakeDocker{containers: map[string]string{}}
	for _, n := range names {
		f.containers[n] = "old"
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return f, cli
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/v1.47")
	f.calls = append(f.calls, r.Method+" "+path)
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"message": msg})
	}
	if path == "/containers/create" {
		if f.refuse != "" {
			fail(http.StatusBadRequest, f.refuse)
			return
		}
		name := r.URL.Query().Get("name")
		if f.containers[name] != "" {
			fail(http.StatusConflict, "name in use")
			return
		}
		io.Copy(io.Discard, r.Body)
		f.containers[name] = "new"
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"Id": name})
		return
	}
	rest, isContainer := strings.CutPrefix(path, "/containers/")
	if !isContainer {
		fail(http.StatusNotFound, "not here")
		return
	}
	name, action, _ := strings.Cut(rest, "/")
	if f.containers[name] == "" {
		fail(http.StatusNotFound, "no such container")
		return
	}
	switch {
	case r.Method == http.MethodDelete && name == f.running && r.URL.Query().Get("force") != "1":
		fail(http.StatusConflict, "container is running")
	case r.Method == http.MethodDelete && name == f.keep:
		fail(http.StatusInternalServerError, "device busy")
	case r.Method == http.MethodDelete:
		delete(f.containers, name)
		w.WriteHeader(http.StatusNoContent)
	case action == "rename":
		f.containers[r.URL.Query().Get("name")] = f.containers[name]
		delete(f.containers, name)
		w.WriteHeader(http.StatusNoContent)
	case action == "json":
		json.NewEncoder(w).Encode(map[string]any{
			"Id": name, "Name": "/" + name, "State": map[string]any{"Status": "exited", "Running": name == f.running},
			"Config": map[string]any{}, "HostConfig": map[string]any{},
			"Mounts": []map[string]string{{"Destination": "/lin_data", "Source": "/nowhere/" + name}},
		})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeDocker) called(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, method+" ") {
			return true
		}
	}
	return false
}

// twoHostServer has "web" on this machine and on host B, "solo" on B only.
func twoHostServer(t *testing.T) (*Server, *fakeDocker, *fakeDocker) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := vm.SaveNodes(configPath, []vm.Node{{Name: "B", DisksRoot: "/d", ISORepo: "/i"}}); err != nil {
		t.Fatal(err)
	}
	here, hereCli := newFakeDocker(t, "web")
	there, thereCli := newFakeDocker(t, "web", "solo")
	s := New(hereCli, filepath.Join(dir, "vms"), configPath, dir, "test")
	s.clients.Seed("B", thereCli)
	return s, here, there
}

func TestPerVMRequestGoesToTheHostItNames(t *testing.T) {
	s, here, there := twoHostServer(t)
	if rec := doRequest(s, http.MethodPost, "/api/vms/web/stop?node=B", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("stop on B: %d %s", rec.Code, rec.Body)
	}
	if here.called(http.MethodPost) || !there.called(http.MethodPost) {
		t.Errorf("stop for B: this machine got %v, B got %v", here.calls, there.calls)
	}
}

func TestPerVMRequestWithoutAHostIsRefusedWhenTwoHaveTheName(t *testing.T) {
	s, here, there := twoHostServer(t)
	rec := doRequest(s, http.MethodDelete, "/api/vms/web?deleteFiles=true", nil)
	if rec.Code == http.StatusNoContent || !strings.Contains(rec.Body.String(), "both") {
		t.Errorf("delete without a host: %d %s", rec.Code, rec.Body)
	}
	if here.containers["web"] == "" || there.containers["web"] == "" {
		t.Errorf("a VM was deleted")
	}
	if rec := doRequest(s, http.MethodPost, "/api/vms/solo/stop", nil); rec.Code != http.StatusNoContent {
		t.Errorf("a name only one host has: %d %s", rec.Code, rec.Body)
	}
	if rec := doRequest(s, http.MethodPost, "/api/vms/solo/stop?node=This+machine", nil); rec.Code != http.StatusNotFound {
		t.Errorf("solo on this machine: %d, want 404", rec.Code)
	}
}

func recreateServer(t *testing.T) (*Server, *fakeDocker, *client.Client, vm.Node, vm.CreateRequest) {
	t.Helper()
	dir := t.TempDir()
	f, cli := newFakeDocker(t, "web")
	node := vm.Node{Name: vm.LocalNodeName, Builtin: true, DisksRoot: filepath.Join(dir, "disks"), ISORepo: dir, VMsDir: filepath.Join(dir, "vms")}
	s := New(cli, node.VMsDir, filepath.Join(dir, "config.json"), dir, "test")
	req := vm.CreateRequest{Name: "web", OSType: "Linux", DiskSize: "10G", Cores: 1, Threads: 1, RAMGB: 1, ISOFiles: []string{}}
	return s, f, cli, node, req
}

func TestFailedRecreateLeavesTheOldContainer(t *testing.T) {
	s, f, cli, node, req := recreateServer(t)
	f.refuse = "no such image"
	if _, err := s.recreateStoppedVM(t.Context(), cli, node, req); err == nil {
		t.Fatalf("the refused create was not reported")
	}
	if len(f.containers) != 1 || f.containers["web"] != "old" {
		t.Errorf("containers after a refused create: %v, want the old web", f.containers)
	}
	f.refuse = ""
	node.ISORepo = ""
	if _, err := s.recreateStoppedVM(t.Context(), cli, node, req); err == nil || !strings.Contains(err.Error(), "ISO") {
		t.Errorf("missing ISO folder: got %v", err)
	}
	if len(f.containers) != 1 || f.containers["web"] != "old" {
		t.Errorf("containers after a missing ISO folder: %v, want the old web", f.containers)
	}
}

func TestRecreateReplacesTheOldContainer(t *testing.T) {
	s, f, cli, node, req := recreateServer(t)
	if _, err := s.recreateStoppedVM(t.Context(), cli, node, req); err != nil {
		t.Fatalf("recreateStoppedVM: %v", err)
	}
	if len(f.containers) != 1 || f.containers["web"] != "new" {
		t.Errorf("containers = %v, want only the new web", f.containers)
	}
	// vm.json can't be written: the half-made container must not stay.
	if err := os.RemoveAll(filepath.Join(node.DisksRoot, "web", "vm.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(node.DisksRoot, "web", "vm.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.containers["web"] = "old"
	startSh := filepath.Join(node.VMsDir, "web", "start.sh")
	before, err := os.ReadFile(startSh)
	if err != nil {
		t.Fatal(err)
	}
	req.Cores = 4
	if _, err := s.recreateStoppedVM(t.Context(), cli, node, req); err == nil {
		t.Fatalf("a vm.json that can't be written was not reported")
	}
	if after, _ := os.ReadFile(startSh); string(after) != string(before) {
		t.Errorf("the old container got the new start.sh")
	}
	if len(f.containers) != 1 || f.containers["web"] != "old" {
		t.Errorf("containers = %v, want the old web", f.containers)
	}
}

func TestFailedCreateLeavesNoFolders(t *testing.T) {
	_, f, cli, node, req := recreateServer(t)
	f.refuse = "no such image"
	req.Name = "fresh"
	if _, err := vm.Create(t.Context(), cli, node, nil, req); err == nil {
		t.Fatal("the refused create was not reported")
	}
	for _, dir := range []string{node.VMsDir, node.DisksRoot} {
		if _, err := os.Stat(filepath.Join(dir, "fresh")); !os.IsNotExist(err) {
			t.Errorf("%s/fresh is left: %v", dir, err)
		}
	}
	// One that was there before is somebody's disk.
	if err := os.Mkdir(filepath.Join(node.DisksRoot, "fresh"), 0o700); err != nil {
		t.Fatal(err)
	}
	vm.Create(t.Context(), cli, node, nil, req)
	if _, err := os.Stat(filepath.Join(node.DisksRoot, "fresh")); err != nil {
		t.Errorf("a folder from before was deleted: %v", err)
	}
}

func TestCreateRefusesANameBeingMade(t *testing.T) {
	s, _, cli, node, req := recreateServer(t)
	req.Name = "fresh"
	s.jobs[jobKey(node, "fresh")] = &vmJob{Kind: "restore", Running: true}
	if status, err := s.createVM(t.Context(), node, cli, nil, req, true); status != http.StatusConflict || err == nil {
		t.Errorf("createVM = %d, %v; want 409", status, err)
	}
	delete(s.jobs, jobKey(node, "fresh"))
	if status, err := s.createVM(t.Context(), node, cli, nil, req, true); err != nil {
		t.Fatalf("createVM = %d, %v", status, err)
	}
	if status, err := s.createVM(t.Context(), node, cli, nil, req, true); status != http.StatusConflict || err == nil {
		t.Errorf("the same name again = %d, %v; want 409", status, err)
	}
	if _, err := os.Stat(filepath.Join(node.DisksRoot, "fresh", "vm.json")); err != nil {
		t.Errorf("the refused request touched the VM's files: %v", err)
	}
}

func TestRecreateNeverStopsAVMStartedMeanwhile(t *testing.T) {
	s, f, cli, node, req := recreateServer(t)
	f.running = "web"
	if _, err := s.recreateStoppedVM(t.Context(), cli, node, req); err == nil || !strings.Contains(err.Error(), "started meanwhile") {
		t.Errorf("got %v", err)
	}
	if len(f.containers) != 1 || f.containers["web"] != "old" {
		t.Errorf("containers = %v, want only the old web", f.containers)
	}
}

func TestRecreateKeepsTheFinishedContainerWhenTheOldOneIsStuck(t *testing.T) {
	s, f, cli, node, req := recreateServer(t)
	f.keep = "web"
	if _, err := s.recreateStoppedVM(t.Context(), cli, node, req); err == nil || !strings.Contains(err.Error(), "device busy") {
		t.Errorf("got %v", err)
	}
	// Its start.sh and vm.json are the new ones already.
	if f.containers["web.godockerhv-ready"] != "new" {
		t.Errorf("containers = %v, want the new one kept for later", f.containers)
	}
}

func TestOneActionPerStackAtATime(t *testing.T) {
	s, _, _ := twoHostServer(t)
	node := vm.Node{Name: vm.LocalNodeName}
	done, ok := s.claimStack(httptest.NewRecorder(), node, "blog")
	if !ok {
		t.Fatal("a free stack was refused")
	}
	rec := httptest.NewRecorder()
	if _, ok := s.claimStack(rec, node, "blog"); ok || rec.Code != http.StatusConflict {
		t.Errorf("a second action: ok %v, %d", ok, rec.Code)
	}
	if _, ok := s.claimStack(httptest.NewRecorder(), vm.Node{Name: "B"}, "blog"); !ok {
		t.Errorf("the same stack name on another host was refused")
	}
	done()
	if _, ok := s.claimStack(httptest.NewRecorder(), node, "blog"); !ok {
		t.Errorf("still held after the action")
	}
}

func TestJobsOfSameNamedVMsStayApart(t *testing.T) {
	s, _, _ := twoHostServer(t)
	here, there := vm.Node{Name: vm.LocalNodeName}, vm.Node{Name: "B"}
	unlocked := false
	s.jobs[jobKey(here, "web")] = &vmJob{Kind: "backup", Running: true, unlock: func() { unlocked = true }}
	if j := s.job(there, "web"); j != nil {
		t.Errorf("B's web shows this machine's job: %+v", j)
	}
	s.endJob(here, "web", errors.New("disk full"))
	if j := s.job(here, "web"); !unlocked || j.Running || j.Error != "disk full" {
		t.Errorf("ended job: %+v, unlocked %v", j, unlocked)
	}
}

func TestABackupBeingRestoredIsNotDeleted(t *testing.T) {
	s := newTestServer(t)
	here := vm.Node{Name: vm.LocalNodeName}
	s.jobs[jobKey(here, "web")] = &vmJob{Kind: "restore", Running: true}
	s.setJobBackup(here, "web", "web_2026-12-05_120000")
	rec := doRequest(s, http.MethodDelete, "/api/restore?node=&dir=&path=srv/web&backup=web_2026-12-05_120000", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("deleting it = %d %s, want 409", rec.Code, rec.Body)
	}
}

func TestClosedTabWaitsForRunningWork(t *testing.T) {
	s, _, _, _, _ := recreateServer(t)
	done := s.working()
	s.lastSeen.Store(0)
	ended := make(chan struct{})
	go s.WatchIdle(time.Hour, func() { close(ended) })
	select {
	case <-ended:
		t.Fatalf("the app ended while a job ran")
	case <-time.After(2500 * time.Millisecond):
	}
	done()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Errorf("the app stays up after the job")
	}
}

func TestSavingTheFoldersKeepsOtherSettings(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := vm.SaveConfig(configPath, vm.Config{StacksDir: "/stacks", BackupDir: "/backups"}); err != nil {
		t.Fatal(err)
	}
	_, cli := newFakeDocker(t)
	s := New(cli, dir, configPath, dir, "test")
	if rec := doRequest(s, http.MethodPost, "/api/config", map[string]string{"disks_root": dir, "iso_repo": dir}); rec.Code != http.StatusOK {
		t.Fatalf("saving: %d %s", rec.Code, rec.Body)
	}
	cfg := vm.LoadConfig(configPath)
	if cfg.StacksDir != "/stacks" || cfg.BackupDir != "/backups" || cfg.DisksRoot != dir {
		t.Errorf("saved %+v", cfg)
	}
	if err := os.WriteFile(configPath, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := doRequest(s, http.MethodPost, "/api/config", map[string]string{"disks_root": dir, "iso_repo": dir}); rec.Code != http.StatusInternalServerError {
		t.Errorf("a damaged config.json was overwritten: %d", rec.Code)
	}
}
