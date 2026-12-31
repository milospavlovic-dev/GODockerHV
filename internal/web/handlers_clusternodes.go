package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/k8s"
	"dockerhv/internal/vm"
)

// claimCluster is ownCluster for a change: it also starts the cluster's
// job, which release gives back when the change is refused.
func (s *Server) claimCluster(w http.ResponseWriter, r *http.Request) (e clusterEntry, release func(), ok bool) {
	name := r.PathValue("name")
	if e, ok = s.ownCluster(w, r); !ok {
		return e, nil, false
	}
	if !s.clusterJobs.begin(name) {
		http.Error(w, "cluster "+name+" is busy", http.StatusConflict)
		return e, nil, false
	}
	// Read again: the job that just ended may have changed the cluster.
	if e, ok = s.ownCluster(w, r); !ok {
		s.clusterJobs.cancel(name)
		return e, nil, false
	}
	release = func() { s.clusterJobs.cancel(name) }
	return e, release, true
}

// ownCluster loads a cluster this app made. Adding, removing and upgrading
// change its file, its token and its network, so only that app may.
func (s *Server) ownCluster(w http.ResponseWriter, r *http.Request) (clusterEntry, bool) {
	name := r.PathValue("name")
	if owner := r.URL.Query().Get("owner"); owner != "" {
		http.Error(w, "only the GODockerHV of "+owner+" can change cluster "+name+": open it there", http.StatusBadRequest)
		return clusterEntry{}, false
	}
	c, err := k8s.Load(s.configPath, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return clusterEntry{}, false
	}
	if c.Kubeconfig == "" {
		http.Error(w, "cluster "+name+" is not finished", http.StatusConflict)
		return clusterEntry{}, false
	}
	return clusterEntry{c: c}, true
}

// runClusterJob runs f as the cluster's job and records a failure in the
// audit log (the request's own line only says it started).
func (s *Server) runClusterJob(r *http.Request, key, action, detail, done string, timeout time.Duration, f func(context.Context) error) {
	entry := jobAuditEntry(r, action, key, detail)
	finished := s.working()
	go func() {
		defer finished()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := f(ctx)
		s.clusterJobs.endWith(key, err, done)
		if err != nil {
			log.Printf("%s %s: %v", action, key, err)
			if s.auth != nil {
				entry.Time, entry.Error = time.Now(), err.Error()
				s.recordAudit(entry)
			}
		}
	}()
}

// waitNodeReady waits until Kubernetes reports the node Ready, on version
// when one is given.
func (s *Server) waitNodeReady(ctx context.Context, c *k8s.Cluster, name, version string, limit time.Duration) error {
	cmd := fmt.Sprintf(`sudo k3s kubectl get node %s --no-headers -o 'custom-columns=R:.status.conditions[?(@.type=="Ready")].status,V:.status.nodeInfo.kubeletVersion'`, name)
	deadline := time.Now().Add(limit)
	for {
		out, err := s.runOnNode(ctx, c, c.Server(), cmd)
		if f := strings.Fields(out); err == nil && len(f) == 2 && f[0] == "True" && (version == "" || f[1] == version) {
			return nil
		}
		if time.Now().After(deadline) {
			if version != "" {
				return fmt.Errorf("%s was not Ready on %s within %s", name, version, limit)
			}
			return fmt.Errorf("%s was not Ready within %s", name, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// waitK3sUp waits until the node answers over SSH and its k3s service runs.
func (s *Server) waitK3sUp(ctx context.Context, c *k8s.Cluster, n k8s.Node, limit time.Duration) error {
	unit := "k3s"
	if n.Role == k8s.RoleAgent {
		unit = "k3s-agent"
	}
	deadline := time.Now().Add(limit)
	for {
		out, err := s.runOnNode(ctx, c, n, "systemctl is-active "+unit)
		if err == nil && strings.TrimSpace(out) == "active" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("k3s on %s did not run within %s", n.VM, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// clusterAutostartOn reports whether the cluster starts with its hosts
// (its server node has an autostart order).
func (s *Server) clusterAutostartOn(ctx context.Context, c *k8s.Cluster) bool {
	node, err := s.resolveNode(c.Server().Host)
	if err != nil {
		return false
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		return false
	}
	vms, err := s.nodeVMs(ctx, node, cli)
	if err != nil {
		return false
	}
	for _, v := range vms {
		if v.Name == c.Server().VM {
			return v.AutostartOrder > 0
		}
	}
	return false
}

func (s *Server) handleClusterAddNode(w http.ResponseWriter, r *http.Request) {
	var sp clusterNodeSpec
	if err := json.NewDecoder(r.Body).Decode(&sp); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	e, release, ok := s.claimCluster(w, r)
	if !ok {
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	c := e.c
	img, err := vm.LookupCloudImage(c.Image)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	server := c.Server()
	localIP := c.Network == vm.LocalIPNetworkName
	if !localIP && sp.Host != server.Host {
		http.Error(w, "the nodes of "+c.Name+" share one host's network: the new node must be on "+server.Host+" too", http.StatusBadRequest)
		return
	}
	node, err := s.resolveNode(sp.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	n := k8s.Node{VM: k8s.NextAgentName(c), Host: node.Name, Role: k8s.RoleAgent}
	cli, status, err := s.checkClusterNodeHost(r.Context(), node, img, n.VM, sp)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	serverNode, err := s.resolveNode(server.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	serverCli, err := s.clients.Get(serverNode.Name, serverNode.SSHHost, serverNode.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	login, err := vm.ReadCloudLogin(r.Context(), serverCli, serverNode, server.VM)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	p := &clusterPlan{c: c, specs: []clusterNodeSpec{sp}, pwHash: login.PasswordHash, prefixes: []int{0}, remoteExe: []string{""}}
	for _, k := range login.SSHKeys {
		if sameSSHKey(k, c.SSHPub) {
			continue
		}
		if p.sshKey == "" {
			p.sshKey = k
		} else {
			p.extraKeys = append(p.extraKeys, k)
		}
	}
	if localIP {
		if net.ParseIP(sp.IP).To4() == nil || net.ParseIP(sp.Gateway).To4() == nil {
			http.Error(w, "give the new node a free address and its gateway", http.StatusBadRequest)
			return
		}
		for _, other := range c.Nodes {
			if other.Address == sp.IP {
				http.Error(w, sp.IP+" is already "+other.VM+"'s", http.StatusBadRequest)
				return
			}
		}
		uplink, exe, status, err := s.prepareLocalIP(r.Context(), node, cli, n.VM, []vm.LocalIP{{IP: sp.IP, Gateway: sp.Gateway}})
		if err != nil {
			http.Error(w, n.VM+": "+err.Error(), status)
			return
		}
		p.prefixes[0], _ = uplink.Subnet.Mask.Size()
		p.remoteExe[0] = exe
		n.Address = sp.IP
		if login.DNS != "" && login.DNS != s.serverGateway(r.Context(), serverCli, server.VM) {
			p.dns = login.DNS
		}
	} else {
		if n.Address = k8s.NextAddress(c); n.Address == "" {
			http.Error(w, "no free address left in the cluster's network", http.StatusConflict)
			return
		}
	}
	if n.HostKeyPriv, n.HostKeyPub, err = k8s.NewKeyPair(""); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	started = true
	s.runClusterJob(r, c.Name, "Add cluster node", n.VM, n.VM+" joined", 30*time.Minute, func(ctx context.Context) error {
		return s.addClusterNode(ctx, p, n, node, cli)
	})
	w.WriteHeader(http.StatusAccepted)
}

// sameSSHKey compares two authorized_keys lines without their comments.
func sameSSHKey(a, b string) bool {
	fa, fb := strings.Fields(a), strings.Fields(b)
	return len(fa) >= 2 && len(fb) >= 2 && fa[0] == fb[0] && fa[1] == fb[1]
}

// serverGateway is the gateway the server node was made with: a DNS server
// equal to it was the default, and a node on another host gets its own.
func (s *Server) serverGateway(ctx context.Context, cli *client.Client, name string) string {
	v, err := docker.GetVM(ctx, cli, name)
	if err != nil {
		return ""
	}
	return v.LocalGW
}

func (s *Server) addClusterNode(ctx context.Context, p *clusterPlan, n k8s.Node, node vm.Node, cli *client.Client) error {
	c := p.c
	s.clusterJobs.step(c.Name, fmt.Sprintf("creating %s on %s", n.VM, n.Host))
	req, err := s.clusterNodeRequest(ctx, cli, node, c, &n, p.specs[0], p, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", n.VM, err)
	}
	networks, err := s.nodeNetworks(ctx, node)
	if err != nil {
		return err
	}
	if _, err := s.createVM(ctx, node, cli, networks, req, true); err != nil {
		return fmt.Errorf("creating %s: %w", n.VM, err)
	}
	c.Nodes = append(c.Nodes, n)
	if err := k8s.Save(s.configPath, c); err != nil {
		return err
	}
	if c.Network == vm.LocalIPNetworkName {
		if err := s.ensureNetdOn(ctx, cli, node, p.remoteExe[0]); err != nil {
			return fmt.Errorf("%s: the Local IP helper on %s did not start: %w", n.VM, node.Name, err)
		}
	}
	if err := docker.StartVM(ctx, cli, n.VM); err != nil {
		return fmt.Errorf("starting %s: %w", n.VM, err)
	}
	s.clusterJobs.step(c.Name, "installing k3s on "+n.VM+" (first boot, packages, k3s): this takes a few minutes")
	if err := s.waitNodeReady(ctx, c, n.VM, "", 25*time.Minute); err != nil {
		return fmt.Errorf("%w (%s stays for a look; Remove takes it away)", err, n.VM)
	}
	if s.clusterAutostartOn(ctx, c) {
		s.clusterJobs.step(c.Name, "adding "+n.VM+" to the start with "+node.Name)
		var members []clusterVM
		for _, m := range c.Nodes {
			if m.Host == node.Name {
				members = append(members, clusterVM{n: m, node: node})
			}
		}
		if _, err := s.clusterAutostartOnHost(ctx, members, true); err != nil {
			return fmt.Errorf("%s joined, but its start with the host was not set: %w", n.VM, err)
		}
	}
	return nil
}

func (s *Server) handleClusterRemoveNode(w http.ResponseWriter, r *http.Request) {
	e, release, ok := s.claimCluster(w, r)
	if !ok {
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	c := e.c
	vmName := r.PathValue("vm")
	i := slices.IndexFunc(c.Nodes, func(n k8s.Node) bool { return n.VM == vmName })
	if i < 0 {
		http.Error(w, vmName+" is not a node of "+c.Name, http.StatusNotFound)
		return
	}
	if c.Nodes[i].Role == k8s.RoleServer {
		http.Error(w, "the server node can't be removed: it is the cluster (Delete cluster removes all of it)", http.StatusBadRequest)
		return
	}
	target := c.Nodes[i]
	node, err := s.resolveNode(target.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	started = true
	s.runClusterJob(r, c.Name, "Remove cluster node", vmName, vmName+" removed", 15*time.Minute, func(ctx context.Context) error {
		return s.removeClusterNode(ctx, c, target, node)
	})
	w.WriteHeader(http.StatusAccepted)
}

// removeClusterNode drains the node (its pods move to the others) when it
// runs, takes it out of Kubernetes, then deletes the VM and its disk.
func (s *Server) removeClusterNode(ctx context.Context, c *k8s.Cluster, target k8s.Node, node vm.Node) error {
	status, err := s.clusterVMStatus(ctx, clusterVM{n: target, node: node})
	if err != nil && !errors.Is(err, errVMMissing) {
		return fmt.Errorf("checking %s (nothing was changed): %w", target.VM, err)
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		return err
	}
	if err := checkNodeVM(ctx, cli, c.Name, target.VM); err != nil {
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	if status == "running" {
		s.clusterJobs.step(c.Name, "moving the pods off "+target.VM+" (drain, at most 5 min)")
		cmd := "sudo k3s kubectl drain " + target.VM + " --ignore-daemonsets --delete-emptydir-data --timeout=300s"
		if _, err := s.runOnNodeFor(ctx, c, c.Server(), cmd, 6*time.Minute); err != nil {
			// drain cordons before it evicts: undo that, or the node stays
			// in the cluster without taking new pods.
			if _, uerr := s.runOnNode(context.WithoutCancel(ctx), c, c.Server(), "sudo k3s kubectl uncordon "+target.VM); uerr != nil {
				return fmt.Errorf("draining %s (it stays in the cluster, but takes no new pods until `kubectl uncordon %s`): %w", target.VM, target.VM, err)
			}
			return fmt.Errorf("draining %s (it stays in the cluster): %w", target.VM, err)
		}
	} else {
		s.clusterJobs.step(c.Name, target.VM+" is not running: no drain, Kubernetes already moved its pods")
	}
	s.clusterJobs.step(c.Name, "taking "+target.VM+" out of Kubernetes")
	if _, err := s.runOnNode(ctx, c, c.Server(), "sudo k3s kubectl delete node "+target.VM+" --ignore-not-found"); err != nil {
		return fmt.Errorf("taking %s out of Kubernetes (is the server node running?): %w", target.VM, err)
	}
	s.clusterJobs.step(c.Name, "deleting "+target.VM+" and its disk")
	if err := removeNodeVM(ctx, cli, node, c.Name, target.VM); err != nil {
		return err
	}
	fresh, err := k8s.Load(s.configPath, c.Name)
	if err != nil {
		return err
	}
	fresh.Nodes = slices.DeleteFunc(fresh.Nodes, func(n k8s.Node) bool { return n.VM == target.VM })
	return k8s.Save(s.configPath, fresh)
}

func (s *Server) handleClusterUpgrades(w http.ResponseWriter, r *http.Request) {
	e, err := s.findCluster(r.Context(), r.PathValue("name"), r.URL.Query().Get("owner"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	channels, err := k3sChannelMap(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	versions := k8s.NextVersions(e.c.Version, channels)
	if versions == nil {
		versions = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"current": e.c.Version, "versions": versions})
}

func (s *Server) handleClusterUpgrade(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	e, release, ok := s.claimCluster(w, r)
	if !ok {
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	channels, err := k3sChannelMap(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !slices.Contains(k8s.NextVersions(e.c.Version, channels), body.Version) {
		http.Error(w, fmt.Sprintf("%s can't go from %s to %q (one minor at a time, no downgrade)", e.c.Name, e.c.Version, body.Version), http.StatusBadRequest)
		return
	}
	vms, err := s.clusterVMs(e)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	started = true
	s.runClusterJob(r, e.c.Name, "Upgrade k3s", body.Version, "upgraded to "+body.Version, 90*time.Minute, func(ctx context.Context) error {
		return s.upgradeCluster(ctx, e, vms, body.Version)
	})
	w.WriteHeader(http.StatusAccepted)
}

// upgradeCluster snapshots every node's disk with the cluster off, then
// upgrades the server and the agents one at a time. Any failure after the
// snapshots puts every node back to its snapshot.
func (s *Server) upgradeCluster(ctx context.Context, e clusterEntry, vms []clusterVM, version string) error {
	c := e.c
	key, old := c.Name, c.Version
	snap := k8s.SnapshotName(old)
	if err := s.stopCluster(ctx, key, vms); err != nil {
		return err
	}
	s.clusterJobs.step(key, fmt.Sprintf("snapshot %s of %d disks", snap, len(vms)))
	if err := eachClusterVM(vms, func(v clusterVM) error { return s.snapshotForUpgrade(ctx, v, snap) }); err != nil {
		err = fmt.Errorf("taking the snapshots (nothing was upgraded): %w", err)
		if serr := s.startCluster(ctx, key, e, vms); serr != nil {
			return errors.Join(err, fmt.Errorf("starting the cluster again: %w", serr))
		}
		return err
	}
	if err := s.startCluster(ctx, key, e, vms); err != nil {
		return fmt.Errorf("starting the cluster before the upgrade (nothing was upgraded): %w", err)
	}
	// Start returns once the agents' VMs run, not once they have booted,
	// and Kubernetes still shows a node Ready for ~40 s after it went down:
	// ask each node itself.
	s.clusterJobs.step(key, "waiting for k3s to run on every node")
	if err := eachClusterVM(vms, func(v clusterVM) error { return s.waitK3sUp(ctx, c, v.n, 5*time.Minute) }); err != nil {
		return fmt.Errorf("before the upgrade (nothing was upgraded): %w", err)
	}
	order := slices.Clone(vms)
	slices.SortStableFunc(order, func(a, b clusterVM) int {
		if a.n.Role == b.n.Role {
			return 0
		}
		if a.n.Role == k8s.RoleServer {
			return -1
		}
		return 1
	})
	for _, v := range order {
		if err := s.upgradeNode(ctx, c, v.n, version); err != nil {
			s.clusterJobs.step(key, "upgrade failed ("+err.Error()+"): rolling back to "+old)
			if rbErr := s.rollbackUpgrade(ctx, key, e, vms, snap); rbErr != nil {
				return fmt.Errorf("upgrade to %s failed: %v; the rollback failed too: %w", version, err, rbErr)
			}
			return fmt.Errorf("upgrade to %s failed, rolled back to %s: %w", version, old, err)
		}
	}
	fresh, err := k8s.Load(s.configPath, c.Name)
	if err != nil {
		return err
	}
	fresh.Version = version
	return k8s.Save(s.configPath, fresh)
}

func (s *Server) upgradeNode(ctx context.Context, c *k8s.Cluster, n k8s.Node, version string) error {
	cmd, err := k8s.UpgradeCommand(n, version)
	if err != nil {
		return err
	}
	s.clusterJobs.step(c.Name, "upgrading k3s on "+n.VM)
	if _, err := s.runOnNodeFor(ctx, c, n, cmd, 10*time.Minute); err != nil {
		// The command is long and says nothing to the user; its own
		// message (stderr) is at the end of the error.
		return fmt.Errorf("installing %s: %s", version, strings.TrimPrefix(err.Error(), cmd+" on "))
	}
	if n.Role == k8s.RoleServer {
		if err := s.waitClusterAPI(ctx, c, n); err != nil {
			return err
		}
	}
	s.clusterJobs.step(c.Name, "waiting for "+n.VM+" to be Ready on "+version)
	return s.waitNodeReady(ctx, c, n.VM, version, 10*time.Minute)
}

// snapshotForUpgrade keeps one upgrade snapshot per disk: the previous
// upgrade's goes first.
func (s *Server) snapshotForUpgrade(ctx context.Context, v clusterVM, snap string) error {
	cli, diskDir, err := s.clusterDisk(ctx, v)
	if err != nil {
		return err
	}
	snaps, err := docker.ListSnapshots(ctx, cli, v.n.VM, diskDir)
	if err != nil {
		return fmt.Errorf("%s: %w", v.n.VM, err)
	}
	for _, old := range snaps {
		if strings.HasPrefix(old, k8s.SnapshotPrefix) {
			if err := docker.DeleteSnapshot(ctx, cli, v.n.VM, diskDir, old); err != nil {
				return fmt.Errorf("%s: deleting the old snapshot %s: %w", v.n.VM, old, err)
			}
		}
	}
	if err := docker.CreateSnapshot(ctx, cli, v.n.VM, diskDir, snap); err != nil {
		return fmt.Errorf("%s: %w", v.n.VM, err)
	}
	return nil
}

func (s *Server) clusterDisk(ctx context.Context, v clusterVM) (*client.Client, string, error) {
	cli, err := s.clients.Get(v.node.Name, v.node.SSHHost, v.node.Password)
	if err != nil {
		return nil, "", err
	}
	diskDir, err := docker.DiskDir(ctx, cli, v.n.VM)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", v.n.VM, err)
	}
	return cli, diskDir, nil
}

func (s *Server) rollbackUpgrade(ctx context.Context, key string, e clusterEntry, vms []clusterVM, snap string) error {
	// Its own time: the upgrade may have used up the job's context, and a
	// rollback that fails at once leaves the cluster half upgraded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
	defer cancel()
	if err := s.stopCluster(ctx, key, vms); err != nil {
		return err
	}
	s.clusterJobs.step(key, "restoring snapshot "+snap+" on every node")
	err := eachClusterVM(vms, func(v clusterVM) error {
		cli, diskDir, err := s.clusterDisk(ctx, v)
		if err != nil {
			return err
		}
		if err := docker.RestoreSnapshot(ctx, cli, v.n.VM, diskDir, snap); err != nil {
			return fmt.Errorf("%s: %w", v.n.VM, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.startCluster(ctx, key, e, vms); err != nil {
		return errors.Join(errors.New("the snapshots are back but the cluster did not start"), err)
	}
	return nil
}
