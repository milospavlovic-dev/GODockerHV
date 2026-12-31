package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/k8s"
	"dockerhv/internal/vm"
)

// clusterEntry is a cluster and the app that keeps its file: owner "" is
// this app, otherwise the remote host whose own GODockerHV made it. The
// nodes' Host names are this app's node names; lost lists nodes on a host
// this app does not know.
type clusterEntry struct {
	c     *k8s.Cluster
	owner string
	lost  map[string]bool
}

func clusterKey(owner, name string) string {
	if owner == "" {
		return name
	}
	return owner + "/" + name
}

// clusterEntries lists this app's clusters, then those of every remote host
// that runs GODockerHV.
func (s *Server) clusterEntries(ctx context.Context) ([]clusterEntry, error) {
	own, err := k8s.List(s.configPath)
	if err != nil {
		return nil, err
	}
	var out []clusterEntry
	for _, c := range own {
		out = append(out, clusterEntry{c: c})
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var remote []clusterEntry
	for _, node := range vm.LoadNodes(s.configPath, s.vmsDir) {
		if node.IsLocal() {
			continue
		}
		wg.Add(1)
		go func(node vm.Node) {
			defer wg.Done()
			list := s.remoteClusters(ctx, node)
			mu.Lock()
			remote = append(remote, list...)
			mu.Unlock()
		}(node)
	}
	wg.Wait()
	sort.Slice(remote, func(i, j int) bool {
		return clusterKey(remote[i].owner, remote[i].c.Name) < clusterKey(remote[j].owner, remote[j].c.Name)
	})
	return append(out, remote...), nil
}

func (s *Server) remoteClusters(ctx context.Context, node vm.Node) []clusterEntry {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := k8s.ListRemote(ctx, node.SSHHost, node.Password)
	if err != nil {
		return nil
	}
	var out []clusterEntry
	for _, c := range list {
		out = append(out, s.mapClusterHosts(c, node))
	}
	return out
}

// mapClusterHosts turns the host names in a remote app's cluster file into
// this app's: that app's own machine is the remote node; any other name
// counts only if this app has a host by that name.
func (s *Server) mapClusterHosts(c *k8s.Cluster, owner vm.Node) clusterEntry {
	e := clusterEntry{c: c, owner: owner.Name, lost: map[string]bool{}}
	for i, n := range c.Nodes {
		if n.Host == vm.LocalNodeName {
			c.Nodes[i].Host = owner.Name
			continue
		}
		if node, err := s.resolveNode(n.Host); err != nil || node.IsLocal() {
			e.lost[n.VM] = true
		}
	}
	return e
}

// findCluster finds one cluster by name and owner ("" = this app's).
func (s *Server) findCluster(ctx context.Context, name, owner string) (clusterEntry, error) {
	if owner == "" {
		c, err := k8s.Load(s.configPath, name)
		if err != nil {
			return clusterEntry{}, err
		}
		return clusterEntry{c: c}, nil
	}
	node, err := s.resolveNode(owner)
	if err != nil || node.IsLocal() {
		return clusterEntry{}, fmt.Errorf("host %q not found", owner)
	}
	for _, e := range s.remoteClusters(ctx, node) {
		if e.c.Name == name {
			return e, nil
		}
	}
	return clusterEntry{}, fmt.Errorf("cluster %s not found on %s", name, owner)
}

// clusterVM is one node VM resolved to its host's Docker client.
type clusterVM struct {
	n    k8s.Node
	node vm.Node
}

func (s *Server) clusterVMs(e clusterEntry) ([]clusterVM, error) {
	var out []clusterVM
	var lost []string
	for _, n := range e.c.Nodes {
		if e.lost[n.VM] {
			lost = append(lost, n.VM)
			continue
		}
		node, err := s.resolveNode(n.Host)
		if err != nil {
			lost = append(lost, n.VM)
			continue
		}
		out = append(out, clusterVM{n: n, node: node})
	}
	if len(lost) > 0 {
		return out, fmt.Errorf("not reachable from here: %s", strings.Join(lost, ", "))
	}
	return out, nil
}

func (s *Server) handleClusterStart(w http.ResponseWriter, r *http.Request) {
	s.clusterPower(w, r, true)
}

func (s *Server) handleClusterStop(w http.ResponseWriter, r *http.Request) {
	s.clusterPower(w, r, false)
}

func (s *Server) clusterPower(w http.ResponseWriter, r *http.Request, start bool) {
	e, err := s.findCluster(r.Context(), r.PathValue("name"), r.URL.Query().Get("owner"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	vms, err := s.clusterVMs(e)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	key := clusterKey(e.owner, e.c.Name)
	if !s.clusterJobs.begin(key) {
		http.Error(w, "cluster "+e.c.Name+" is busy", http.StatusConflict)
		return
	}
	action, done := "Stop cluster", "stopped"
	if start {
		action, done = "Start cluster", "running"
	}
	entry := jobAuditEntry(r, action, key, "")
	finished := s.working()
	go func() {
		defer finished()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		var err error
		if start {
			err = s.startCluster(ctx, key, e, vms)
		} else {
			err = s.stopCluster(ctx, key, vms)
		}
		s.clusterJobs.endWith(key, err, done)
		if err != nil {
			log.Printf("%s %s: %v", entry.Action, key, err)
			if s.auth != nil {
				entry.Time, entry.Error = time.Now(), err.Error()
				s.recordAudit(entry)
			}
		}
	}()
	w.WriteHeader(http.StatusAccepted)
}

// startCluster starts the server, waits for its k3s API, then the agents
// together: an agent started first only retries until the server is up.
func (s *Server) startCluster(ctx context.Context, key string, e clusterEntry, vms []clusterVM) error {
	var server clusterVM
	var agents []clusterVM
	for _, v := range vms {
		if v.n.Role == k8s.RoleServer {
			server = v
		} else {
			agents = append(agents, v)
		}
	}
	s.clusterJobs.step(key, "starting "+server.n.VM)
	if err := s.startClusterVM(ctx, server); err != nil {
		return err
	}
	s.clusterJobs.step(key, "waiting for the Kubernetes API on "+server.n.VM)
	if err := s.waitClusterAPI(ctx, e.c, server.n); err != nil {
		return err
	}
	if len(agents) == 0 {
		return nil
	}
	s.clusterJobs.step(key, fmt.Sprintf("starting %d agents", len(agents)))
	return eachClusterVM(agents, func(v clusterVM) error { return s.startClusterVM(ctx, v) })
}

// stopCluster stops the agents together, then the server: a normal Stop
// (guest shutdown), so the pods end cleanly.
func (s *Server) stopCluster(ctx context.Context, key string, vms []clusterVM) error {
	var server []clusterVM
	var agents []clusterVM
	for _, v := range vms {
		if v.n.Role == k8s.RoleServer {
			server = append(server, v)
		} else {
			agents = append(agents, v)
		}
	}
	if len(agents) > 0 {
		s.clusterJobs.step(key, fmt.Sprintf("stopping %d agents", len(agents)))
		if err := eachClusterVM(agents, func(v clusterVM) error { return s.stopClusterVM(ctx, v) }); err != nil {
			return err
		}
	}
	for _, v := range server {
		s.clusterJobs.step(key, "stopping "+v.n.VM)
		if err := s.stopClusterVM(ctx, v); err != nil {
			return err
		}
	}
	return nil
}

func eachClusterVM(vms []clusterVM, f func(clusterVM) error) error {
	errs := make([]error, len(vms))
	var wg sync.WaitGroup
	for i, v := range vms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = f(v)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (s *Server) clusterVMStatus(ctx context.Context, v clusterVM) (string, error) {
	cli, err := s.clients.Get(v.node.Name, v.node.SSHHost, v.node.Password)
	if err != nil {
		return "", err
	}
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		return "", err
	}
	for _, x := range vms {
		if x.Name == v.n.VM {
			return x.Status, nil
		}
	}
	return "", fmt.Errorf("VM %s is missing on %s: %w", v.n.VM, v.node.Name, errVMMissing)
}

// errVMMissing tells "the host answered and has no such VM" apart from a
// host that did not answer: only the first lets Remove node skip the drain.
var errVMMissing = errors.New("no such VM")

// removeNodeVM deletes a cluster node's VM and its folders, but only when
// the container carries this cluster's label: a VM the user made later
// under a node's name is not ours to delete.
func removeNodeVM(ctx context.Context, cli *client.Client, node vm.Node, cluster, name string) error {
	if err := checkNodeVM(ctx, cli, cluster, name); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	diskDir, err := docker.DiskDir(ctx, cli, name)
	if err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("deleting %s: %w", name, err)
	}
	if err := docker.RemoveVM(ctx, cli, name); err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("deleting %s: %w", name, err)
	}
	return vm.RemoveVMFiles(ctx, cli, node, name, diskDir, true)
}

// checkNodeVM refuses a VM named like a node that lacks this cluster's
// label. A missing VM passes: only its folders are left to remove.
func checkNodeVM(ctx context.Context, cli *client.Client, cluster, name string) error {
	v, err := docker.GetVM(ctx, cli, name)
	switch {
	case client.IsErrNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("checking %s: %w", name, err)
	case v.Cluster != cluster:
		return fmt.Errorf("%s is not a node of cluster %s (it may be a VM made later under that name), so it was left alone", name, cluster)
	}
	return nil
}

func (s *Server) startClusterVM(ctx context.Context, v clusterVM) error {
	status, err := s.clusterVMStatus(ctx, v)
	if err != nil {
		return err
	}
	if status == "running" {
		return nil
	}
	cli, err := s.clients.Get(v.node.Name, v.node.SSHHost, v.node.Password)
	if err != nil {
		return err
	}
	if _, err := s.startVM(ctx, v.node, cli, v.n.VM); err != nil {
		return fmt.Errorf("starting %s: %w", v.n.VM, err)
	}
	return nil
}

func (s *Server) stopClusterVM(ctx context.Context, v clusterVM) error {
	status, err := s.clusterVMStatus(ctx, v)
	if err != nil {
		return err
	}
	if stoppedStates[status] {
		return nil
	}
	cli, err := s.clients.Get(v.node.Name, v.node.SSHHost, v.node.Password)
	if err != nil {
		return err
	}
	if err := docker.StopVM(ctx, cli, v.n.VM); err != nil {
		return fmt.Errorf("stopping %s: %w", v.n.VM, err)
	}
	return nil
}

// waitClusterAPI waits until k3s on the server answers /readyz.
func (s *Server) waitClusterAPI(ctx context.Context, c *k8s.Cluster, server k8s.Node) error {
	deadline := time.Now().Add(3 * time.Minute)
	var last error
	for time.Now().Before(deadline) {
		out, err := s.runOnNode(ctx, c, server, "sudo k3s kubectl get --raw /readyz")
		if err == nil && strings.TrimSpace(out) == "ok" {
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	if last != nil {
		return fmt.Errorf("the Kubernetes API on %s did not answer in 3 minutes: %w", server.VM, last)
	}
	return fmt.Errorf("the Kubernetes API on %s did not answer in 3 minutes", server.VM)
}

// clusterStateCmd prints the nodes (name, Ready, kubelet version), a
// separator, then every pod's namespace and phase.
const clusterStateCmd = `sudo k3s kubectl get nodes --no-headers -o 'custom-columns=N:.metadata.name,R:.status.conditions[?(@.type=="Ready")].status,V:.status.nodeInfo.kubeletVersion' && echo --- && sudo k3s kubectl get pods -A --no-headers -o 'custom-columns=NS:.metadata.namespace,P:.status.phase'`

type clusterState struct {
	Nodes       map[string]string `json:"nodes"` // VM name -> Ready | NotReady
	Version     string            `json:"version"`
	PodsRunning int               `json:"pods_running"`
	PodsOther   map[string]int    `json:"pods_other,omitempty"` // phase -> count, user pods not running
}

// parseClusterState counts only the user's pods: kube-system belongs to k3s.
func parseClusterState(out string) clusterState {
	st := clusterState{Nodes: map[string]string{}}
	nodes, pods, _ := strings.Cut(out, "---\n")
	var versions []string
	for _, line := range strings.Split(nodes, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		st.Nodes[f[0]] = map[bool]string{true: "Ready", false: "NotReady"}[f[1] == "True"]
		if !slices.Contains(versions, f[2]) {
			versions = append(versions, f[2])
		}
	}
	st.Version = strings.Join(versions, ", ")
	for _, line := range strings.Split(pods, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] == "kube-system" {
			continue
		}
		if f[1] == "Running" {
			st.PodsRunning++
			continue
		}
		if f[1] == "Succeeded" {
			continue
		}
		if st.PodsOther == nil {
			st.PodsOther = map[string]int{}
		}
		st.PodsOther[f[1]]++
	}
	return st
}

// handleClusterState asks the server node how Kubernetes sees the cluster.
func (s *Server) handleClusterState(w http.ResponseWriter, r *http.Request) {
	e, err := s.findCluster(r.Context(), r.PathValue("name"), r.URL.Query().Get("owner"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	server := e.c.Server()
	if e.lost[server.VM] {
		http.Error(w, server.VM+" is not reachable from here", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := s.runOnNode(ctx, e.c, server, clusterStateCmd)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(parseClusterState(out))
}

// handleClusterAutostart puts the cluster's nodes at the end of each host's
// autostart order (server first, 60 s before the agents) or takes them out.
func (s *Server) handleClusterAutostart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	e, err := s.findCluster(r.Context(), r.PathValue("name"), r.URL.Query().Get("owner"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	vms, err := s.clusterVMs(e)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	byHost := map[string][]clusterVM{}
	var hosts []string
	for _, v := range vms {
		if _, ok := byHost[v.node.Name]; !ok {
			hosts = append(hosts, v.node.Name)
		}
		byHost[v.node.Name] = append(byHost[v.node.Name], v)
	}
	for _, h := range hosts {
		if status, err := s.clusterAutostartOnHost(r.Context(), byHost[h], body.Enabled); err != nil {
			http.Error(w, err.Error(), status)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) clusterAutostartOnHost(ctx context.Context, members []clusterVM, enabled bool) (int, error) {
	node := members[0].node
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		return http.StatusBadGateway, err
	}
	exe, ordered, err := s.autostartBinary(ctx, node)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if !ordered {
		return http.StatusBadRequest, fmt.Errorf("an autostart order on %s needs GODockerHV installed there", node.Name)
	}
	vms, err := s.nodeVMs(ctx, node, cli)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	settings := clusterAutostartOrder(vms, members, enabled)
	keep := false
	for _, set := range settings {
		if set[0] > 0 {
			keep = true
		}
	}
	if err := s.applyAutostart(ctx, node, cli, exe, settings, keep); err != nil {
		return http.StatusInternalServerError, err
	}
	return 0, nil
}

// clusterAutostartOrder is the host's new autostart order: the other ordered
// VMs keep their sequence and delays, the cluster's nodes go after them
// (server first, 60 s for k3s to come up) or get order 0.
func clusterAutostartOrder(vms []docker.VM, members []clusterVM, enabled bool) map[string][2]int {
	isMember := map[string]bool{}
	for _, m := range members {
		isMember[m.n.VM] = true
	}
	var others []docker.VM
	for _, v := range vms {
		if v.AutostartOrder > 0 && !isMember[v.Name] {
			others = append(others, v)
		}
	}
	sort.SliceStable(others, func(i, j int) bool { return others[i].AutostartOrder < others[j].AutostartOrder })
	settings := map[string][2]int{}
	for i, v := range others {
		settings[v.Name] = [2]int{i + 1, v.AutostartDelay}
	}
	next := len(others) + 1
	sorted := append([]clusterVM(nil), members...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].n.Role == k8s.RoleServer && sorted[j].n.Role != k8s.RoleServer
	})
	for _, m := range sorted {
		if !enabled {
			settings[m.n.VM] = [2]int{0, 0}
			continue
		}
		delay := 0
		if m.n.Role == k8s.RoleServer {
			delay = 60
		}
		settings[m.n.VM] = [2]int{next, delay}
		next++
	}
	return settings
}
