package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/k8s"
	"dockerhv/internal/vm"
)

// clusterJob is the progress of making a cluster.
type clusterJob struct {
	Running bool     `json:"running"`
	Step    string   `json:"step"`
	Error   string   `json:"error,omitempty"`
	Log     []string `json:"log"`

	before *clusterJob // what a refused job gives back (see cancel)
}

type clusterJobs struct {
	mu sync.Mutex
	m  map[string]*clusterJob
}

func (j *clusterJobs) begin(name string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.m == nil {
		j.m = map[string]*clusterJob{}
	}
	cur := j.m[name]
	if cur != nil && cur.Running {
		return false
	}
	if cur != nil {
		cur.before = nil
	}
	j.m[name] = &clusterJob{Running: true, before: cur}
	return true
}

// cancel ends a job that was refused before it did anything: the outcome
// of the one before it shows again.
func (j *clusterJobs) cancel(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if cur := j.m[name]; cur != nil && cur.before != nil {
		j.m[name] = cur.before
	} else {
		delete(j.m, name)
	}
}

func (j *clusterJobs) step(name, step string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if cur := j.m[name]; cur != nil {
		if cur.Step != step {
			cur.Log = append(cur.Log, time.Now().Format("15:04:05")+" "+step)
		}
		cur.Step = step
	}
}

func (j *clusterJobs) end(name string, err error) {
	j.endWith(name, err, "ready")
}

// endWith finishes a job; done is the last step when it worked.
func (j *clusterJobs) endWith(name string, err error, done string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if cur := j.m[name]; cur != nil {
		cur.Running = false
		if err != nil {
			cur.Error = err.Error()
			cur.Log = append(cur.Log, time.Now().Format("15:04:05")+" failed: "+err.Error())
		} else {
			cur.Step = done
			cur.Log = append(cur.Log, time.Now().Format("15:04:05")+" "+done)
		}
	}
}

func (j *clusterJobs) get(name string) *clusterJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	if cur := j.m[name]; cur != nil {
		c := *cur
		c.Log = append([]string(nil), cur.Log...)
		return &c
	}
	return nil
}

func (j *clusterJobs) forget(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.m, name)
}

// k3sChannels caches k3s's release channels (stable, latest).
var k3sChannels struct {
	mu      sync.Mutex
	at      time.Time
	stable  string
	latest  string
	all     map[string]string // channel id (stable, latest, v1.34, ...) -> its newest version
	lastErr error
}

func k3sVersions(ctx context.Context) (string, string, error) {
	k3sChannels.mu.Lock()
	defer k3sChannels.mu.Unlock()
	if time.Since(k3sChannels.at) < time.Hour && k3sChannels.stable != "" {
		return k3sChannels.stable, k3sChannels.latest, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://update.k3s.io/v1-release/channels", nil)
	if err != nil {
		return "", "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("asking k3s for its versions: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("asking k3s for its versions: %s", resp.Status)
	}
	var body struct {
		Data []struct {
			ID     string `json:"id"`
			Latest string `json:"latest"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", "", fmt.Errorf("reading k3s's versions: %w", err)
	}
	// Kept only when this answer is whole: a bad one must not replace the
	// channels cached from a good one.
	all := map[string]string{}
	for _, d := range body.Data {
		if k8s.ValidateVersion(d.Latest) == nil {
			all[d.ID] = d.Latest
		}
	}
	if all["stable"] == "" {
		return "", "", fmt.Errorf("k3s named no stable version")
	}
	k3sChannels.all, k3sChannels.stable, k3sChannels.latest = all, all["stable"], all["latest"]
	k3sChannels.at = time.Now()
	return k3sChannels.stable, k3sChannels.latest, nil
}

// k3sChannelMap is every channel k3s names, for picking upgrades.
func k3sChannelMap(ctx context.Context) (map[string]string, error) {
	if _, _, err := k3sVersions(ctx); err != nil {
		return nil, err
	}
	k3sChannels.mu.Lock()
	defer k3sChannels.mu.Unlock()
	return k3sChannels.all, nil
}

func (s *Server) handleK3sVersions(w http.ResponseWriter, r *http.Request) {
	stable, latest, err := k3sVersions(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"stable": stable, "latest": latest})
}

// handleListClusters lists the clusters this app made, with each node's
// VM state. No secret leaves here.
func (s *Server) handleListClusters(w http.ResponseWriter, r *http.Request) {
	list, err := s.clusterEntries(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type nodeOut struct {
		VM        string `json:"vm"`
		Host      string `json:"host"`
		Role      string `json:"role"`
		Address   string `json:"address"`
		Status    string `json:"status"`
		Autostart bool   `json:"autostart"`
		Gateway   string `json:"gateway,omitempty"` // Local IP only
	}
	type clusterOut struct {
		Name          string      `json:"name"`
		Owner         string      `json:"owner,omitempty"`
		Image         string      `json:"image"`
		Version       string      `json:"version"`
		Network       string      `json:"network"`
		User          string      `json:"user"`
		Nodes         []nodeOut   `json:"nodes"`
		HasKubeconfig bool        `json:"has_kubeconfig"`
		Job           *clusterJob `json:"job,omitempty"`
		Created       time.Time   `json:"created"`
	}
	type vmState struct {
		status    string
		autostart bool
		gateway   string
	}
	states := map[string]map[string]vmState{}
	hostStates := func(host string) map[string]vmState {
		if st, ok := states[host]; ok {
			return st
		}
		st := map[string]vmState{}
		if node, err := s.resolveNode(host); err == nil {
			if cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password); err == nil {
				if vms, err := s.nodeVMs(r.Context(), node, cli); err == nil {
					for _, v := range vms {
						st[v.Name] = vmState{v.Status, v.AutostartOrder > 0, v.LocalGW}
					}
				}
			}
		}
		states[host] = st
		return st
	}
	out := []clusterOut{}
	for _, e := range list {
		c := e.c
		co := clusterOut{Name: c.Name, Owner: e.owner, Image: c.Image, Version: c.Version, Network: c.Network, User: c.User,
			HasKubeconfig: c.Kubeconfig != "", Job: s.clusterJobs.get(clusterKey(e.owner, c.Name)), Created: c.Created}
		for _, n := range c.Nodes {
			no := nodeOut{VM: n.VM, Host: n.Host, Role: n.Role, Address: n.Address, Status: "not reachable from here"}
			if !e.lost[n.VM] {
				st, ok := hostStates(n.Host)[n.VM]
				no.Status, no.Autostart, no.Gateway = st.status, st.autostart, st.gateway
				if !ok {
					no.Status = "missing"
				}
			}
			co.Nodes = append(co.Nodes, no)
		}
		out = append(out, co)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

type clusterNodeSpec struct {
	Host    string `json:"host"`
	Cores   int    `json:"cores"`
	RAMGB   int    `json:"ram_gb"`
	DiskGB  int    `json:"disk_gb"`
	IP      string `json:"ip"`
	Gateway string `json:"gateway"`
}

// clusterPlan is a validated create request, ready for the job.
type clusterPlan struct {
	c         *k8s.Cluster
	specs     []clusterNodeSpec
	sshKey    string
	extraKeys []string // more of the user's own keys (a node added later copies them all)
	pwHash    string
	dns       string
	prefixes  []int
	remoteExe []string
	oneHost   *vm.Node
	apiHost   string // the name the user's browser reached this app by
}

func (s *Server) handleCreateCluster(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string            `json:"name"`
		Image    string            `json:"image"`
		Version  string            `json:"version"`
		User     string            `json:"user"`
		SSHKey   string            `json:"ssh_key"`
		Password string            `json:"password"`
		DNS      string            `json:"dns"`
		Nodes    []clusterNodeSpec `json:"nodes"` // the first one is the server
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	plan, status, err := s.planCluster(r, body.Name, body.Image, body.Version, body.User, strings.TrimSpace(body.SSHKey), body.Password, strings.TrimSpace(body.DNS), body.Nodes)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	if !s.clusterJobs.begin(plan.c.Name) {
		http.Error(w, "cluster "+plan.c.Name+" is being made already", http.StatusConflict)
		return
	}
	// Another one may have been made while this one was planned.
	if _, err := k8s.Load(s.configPath, plan.c.Name); err == nil {
		s.clusterJobs.cancel(plan.c.Name)
		http.Error(w, "a cluster named "+plan.c.Name+" exists already", http.StatusConflict)
		return
	}
	if err := k8s.Save(s.configPath, plan.c); err != nil {
		s.clusterJobs.end(plan.c.Name, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	finished := s.working()
	go func() {
		defer finished()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		s.clusterJobs.end(plan.c.Name, s.buildCluster(ctx, plan))
	}()
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) planCluster(r *http.Request, name, image, version, user, sshKey, password, dns string, specs []clusterNodeSpec) (*clusterPlan, int, error) {
	bad := func(format string, a ...any) (*clusterPlan, int, error) {
		return nil, http.StatusBadRequest, fmt.Errorf(format, a...)
	}
	if err := vm.ValidateClusterName(name); err != nil {
		return bad("%v", err)
	}
	if _, err := k8s.Load(s.configPath, name); err == nil {
		return nil, http.StatusConflict, fmt.Errorf("a cluster named %s exists already", name)
	}
	img, err := vm.LookupCloudImage(image)
	if err != nil {
		return bad("%v", err)
	}
	if err := k8s.ValidateVersion(version); err != nil {
		return bad("%v", err)
	}
	if err := vm.ValidateCloudUser(user); err != nil {
		return bad("%v", err)
	}
	if sshKey != "" {
		if err := vm.ValidateSSHKey(sshKey); err != nil {
			return bad("%v", err)
		}
	}
	plan := &clusterPlan{specs: specs, sshKey: sshKey, dns: dns}
	if password != "" {
		if len(password) < 8 {
			return bad("the password must have at least 8 characters")
		}
		if plan.pwHash, err = vm.HashGuestPassword(password); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	if dns != "" && net.ParseIP(dns).To4() == nil {
		return bad("DNS server %q is not an IPv4 address", dns)
	}
	if len(specs) < 1 || len(specs) > 16 {
		return bad("a cluster has 1 server and 0 to 15 agents")
	}

	localIP := true
	hosts := map[string]bool{}
	for _, sp := range specs {
		hosts[sp.Host] = true
		if sp.IP == "" {
			localIP = false
		}
	}
	if !localIP && len(hosts) > 1 {
		return bad("nodes on more than one host need '%s' addresses (the hosts' own network connects them)", vm.LocalIPNetworkName)
	}

	c := &k8s.Cluster{Name: name, Image: img.Key, Version: version, User: user, Created: time.Now()}
	if c.Token, err = k8s.NewToken(); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if c.SSHKey, c.SSHPub, err = k8s.NewKeyPair("godockerhv-" + name); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	var subnet int
	if !localIP {
		node, err := s.resolveNode(specs[0].Host)
		if err != nil {
			return bad("%v", err)
		}
		subnet, err = s.freeClusterSubnet(r.Context(), node)
		if err != nil {
			return nil, http.StatusConflict, err
		}
		c.Network = "k8s-" + name
		c.Prefix = 24
	} else {
		c.Network = vm.LocalIPNetworkName
	}

	seenIP := map[string]bool{}
	for i, sp := range specs {
		role := k8s.RoleAgent
		vmName := fmt.Sprintf("%s-agent%d", name, i)
		if i == 0 {
			role, vmName = k8s.RoleServer, name+"-server"
		}
		node, err := s.resolveNode(sp.Host)
		if err != nil {
			return bad("%v", err)
		}
		cli, status, err := s.checkClusterNodeHost(r.Context(), node, img, vmName, sp)
		if err != nil {
			return nil, status, err
		}
		n := k8s.Node{VM: vmName, Host: node.Name, Role: role}
		if n.HostKeyPriv, n.HostKeyPub, err = k8s.NewKeyPair(""); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		prefix, exe := 0, ""
		if localIP {
			if seenIP[sp.IP] {
				return bad("%s is given to two nodes", sp.IP)
			}
			seenIP[sp.IP] = true
			uplink, e, status, err := s.prepareLocalIP(r.Context(), node, cli, vmName, []vm.LocalIP{{IP: sp.IP, Gateway: sp.Gateway}})
			if err != nil {
				return nil, status, fmt.Errorf("%s: %w", vmName, err)
			}
			prefix, _ = uplink.Subnet.Mask.Size()
			exe = e
			n.Address = sp.IP
			if c.Prefix == 0 {
				c.Prefix = prefix
			}
		} else {
			n.Address = fmt.Sprintf("10.77.%d.%d", subnet, 11+i)
			nodeCopy := node
			plan.oneHost = &nodeCopy
		}
		plan.prefixes = append(plan.prefixes, prefix)
		plan.remoteExe = append(plan.remoteExe, exe)
		c.Nodes = append(c.Nodes, n)
	}
	if plan.oneHost != nil && !plan.oneHost.IsLocal() {
		c.APIHost = sshHostName(plan.oneHost.SSHHost)
	}
	if s.auth != nil {
		plan.apiHost = requestHost(r)
	}
	plan.c = c
	return plan, 0, nil
}

// checkClusterNodeHost checks that node can hold a new cluster node VM.
func (s *Server) checkClusterNodeHost(ctx context.Context, node vm.Node, img vm.CloudImage, vmName string, sp clusterNodeSpec) (*client.Client, int, error) {
	if node.DisksRoot == "" || node.ISORepo == "" {
		return nil, http.StatusConflict, fmt.Errorf("the disks and ISO folders are not set for %s", node.Name)
	}
	if err := vm.ValidateResources(sp.Cores, 1, sp.RAMGB); err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("%s: %v", vmName, err)
	}
	if sp.DiskGB < img.MinGB {
		return nil, http.StatusBadRequest, fmt.Errorf("%s: %s needs a disk of at least %d GB", vmName, img.Name, img.MinGB)
	}
	cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	files, err := docker.CloudImageFiles(ctx, cli, node.DisksRoot)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	have := false
	for _, f := range files {
		have = have || f == img.File
	}
	if !have {
		return nil, http.StatusConflict, fmt.Errorf("%s is not downloaded on %s yet (New VM → Cloud image → Download)", img.Name, node.Name)
	}
	why, err := s.nameInUse(ctx, node, cli, vmName, true)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if why != "" {
		return nil, http.StatusConflict, fmt.Errorf("%s", why)
	}
	return cli, 0, nil
}

// freeClusterSubnet picks the third octet of a 10.77.x.0/24 that no other
// cluster of this app uses, nor one that node's own GODockerHV made: their
// nodes would share a segment.
func (s *Server) freeClusterSubnet(ctx context.Context, node vm.Node) (int, error) {
	list, err := k8s.List(s.configPath)
	if err != nil {
		return 0, err
	}
	nets, err := s.nodeNetworks(ctx, node)
	if err != nil {
		return 0, err
	}
	if !node.IsLocal() {
		remote, err := k8s.ListRemote(ctx, node.SSHHost, node.Password)
		if err != nil {
			return 0, fmt.Errorf("reading the clusters of %s: %w", node.Name, err)
		}
		list = append(list, remote...)
	}
	return freeSubnet(list, nets)
}

func freeSubnet(list []*k8s.Cluster, nets []vm.Network) (int, error) {
	used := map[string]bool{}
	for _, n := range nets {
		if octet, ok := strings.CutPrefix(strings.TrimSuffix(n.McastAddr, ".1"), "239.77."); ok {
			used[octet] = true
		}
	}
	for _, c := range list {
		for _, n := range c.Nodes {
			if parts := strings.Split(n.Address, "."); len(parts) == 4 && parts[0] == "10" && parts[1] == "77" {
				used[parts[2]] = true
			}
		}
	}
	for i := 0; i < 250; i++ {
		if !used[strconv.Itoa(i)] {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no free cluster subnet left in 10.77.0.0/16")
}

// sshHostName is the host part of a node's ssh_host (user@host:port).
func sshHostName(sshHost string) string {
	h := sshHost
	if i := strings.LastIndex(h, "@"); i >= 0 {
		h = h[i+1:]
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

// apiNames are the names and addresses the server's certificate must
// cover for a one-host cluster reached through a host port.
func (s *Server) apiNames(node vm.Node) []string {
	names := []string{"127.0.0.1", "localhost"}
	if !node.IsLocal() {
		return append(names, sshHostName(node.SSHHost))
	}
	if hn, err := os.Hostname(); err == nil {
		names = append(names, hn)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
				names = append(names, ipn.IP.String())
			}
		}
	}
	return names
}

func (s *Server) buildCluster(ctx context.Context, p *clusterPlan) error {
	c := p.c
	name := c.Name
	if p.oneHost != nil {
		s.clusterJobs.step(name, "creating network "+c.Network)
		if err := s.ensureClusterNetwork(c); err != nil {
			return err
		}
	}
	for i := range c.Nodes {
		n := &c.Nodes[i]
		sp := p.specs[i]
		s.clusterJobs.step(name, fmt.Sprintf("creating %s on %s", n.VM, n.Host))
		node, err := s.resolveNode(n.Host)
		if err != nil {
			return err
		}
		cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
		if err != nil {
			return err
		}
		req, err := s.clusterNodeRequest(ctx, cli, node, c, n, sp, p, i)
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
		if c.Network == vm.LocalIPNetworkName {
			if err := s.ensureNetdOn(ctx, cli, node, p.remoteExe[i]); err != nil {
				return fmt.Errorf("%s: the Local IP helper on %s did not start: %w", n.VM, node.Name, err)
			}
		}
		if err := docker.StartVM(ctx, cli, n.VM); err != nil {
			return fmt.Errorf("starting %s: %w", n.VM, err)
		}
		if err := k8s.Save(s.configPath, c); err != nil {
			return err
		}
	}

	server := c.Server()
	want := len(c.Nodes)
	deadline := time.Now().Add(25 * time.Minute)
	s.clusterJobs.step(name, "installing k3s (first boot, packages, k3s): this takes a few minutes")
	for {
		out, err := s.runOnNode(ctx, c, server, "sudo k3s kubectl get nodes --no-headers 2>/dev/null || true")
		if err == nil {
			ready := 0
			for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
				if f := strings.Fields(l); len(f) >= 2 && f[1] == "Ready" {
					ready++
				}
			}
			if ready > 0 {
				s.clusterJobs.step(name, fmt.Sprintf("k3s: %d of %d nodes ready", ready, want))
			}
			if ready >= want {
				break
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the nodes were not ready within 25 minutes (the VMs stay for a look: SSH as %s)", c.User)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	s.clusterJobs.step(name, "fetching the kubeconfig")
	kc, err := s.runOnNode(ctx, c, server, "sudo cat /etc/rancher/k3s/k3s.yaml")
	if err != nil {
		return err
	}
	c.Kubeconfig = kc
	return k8s.Save(s.configPath, c)
}

func (s *Server) clusterNodeRequest(ctx context.Context, cli *client.Client, node vm.Node, c *k8s.Cluster, n *k8s.Node, sp clusterNodeSpec, p *clusterPlan, i int) (vm.CreateRequest, error) {
	req := vm.CreateRequest{
		OSType: "Linux", Name: n.VM, ISOFiles: []string{}, ExtraDiskSizes: []string{},
		DiskSize: strconv.Itoa(sp.DiskGB) + "G", Cores: sp.Cores, Threads: 1, RAMGB: sp.RAMGB,
		Node: node.Name, Network: c.Network,
		CloudImage: c.Image, CloudUser: c.User, CloudSSHKey: p.sshKey,
		Cluster: c.Name, ClusterRole: n.Role,
	}
	var err error
	for _, port := range []struct {
		dst *uint16
		low uint16
	}{{&req.PortVNC, 8007}, {&req.PortVNCRaw, 5901}, {&req.PortRDP, 3390}, {&req.PortSSH, 2223}} {
		if *port.dst, err = vm.SuggestPort(ctx, cli, node, port.low); err != nil {
			return req, err
		}
	}
	iface := "lan0"
	var sans []string
	if c.Network == vm.LocalIPNetworkName {
		req.LocalIPs = []vm.LocalIP{{IP: sp.IP, Gateway: sp.Gateway}}
	} else {
		iface = "net1"
		req.CloudAddress = fmt.Sprintf("%s/%d", n.Address, c.Prefix)
		if n.Role == k8s.RoleServer {
			if req.PortK8sAPI, err = vm.SuggestPort(ctx, cli, node, 16443); err != nil {
				return req, err
			}
			c.APIPort = req.PortK8sAPI
			if node.IsLocal() && s.auth == nil {
				req.K8sAPIHostIP = "127.0.0.1"
			} else {
				req.K8sAPIHostIP = "0.0.0.0"
			}
			sans = s.apiNames(node)
			if k8s.ValidCertName(p.apiHost) && !slices.Contains(sans, p.apiHost) {
				sans = append(sans, p.apiHost)
			}
		}
	}
	n.SSHPort = req.PortSSH
	cmd, err := k8s.InstallCommand(c, *n, iface, sans)
	if err != nil {
		return req, err
	}
	req.CloudInit = &vm.CloudInit{
		PasswordHash: p.pwHash, LocalIPPrefix: p.prefixes[i], DNS: p.dns,
		ExtraSSHKeys: append([]string{c.SSHPub}, p.extraKeys...), RunCmd: []string{cmd},
		HostKeyPriv: n.HostKeyPriv, HostKeyPub: n.HostKeyPub,
	}
	return req, nil
}

// ensureClusterNetwork adds the cluster's own custom network (a multicast
// segment between its VMs on one host).
func (s *Server) ensureClusterNetwork(c *k8s.Cluster) error {
	octet := strings.Split(c.Server().Address, ".")[2]
	addr := "239.77." + octet + ".1"
	if err := vm.ValidateMcastAddr(addr); err != nil {
		return err
	}
	return vm.UpdateNetworks(vm.NetworksPath(s.configPath), func(nets []vm.Network) ([]vm.Network, error) {
		for _, n := range nets {
			if n.Name == c.Network {
				return nets, nil
			}
		}
		for _, n := range nets {
			if n.McastAddr == addr {
				return nil, fmt.Errorf("network %s already uses %s", n.Name, addr)
			}
		}
		return append(nets, vm.Network{Name: c.Network, McastAddr: addr, McastPort: 7700}), nil
	})
}

// runOnNode runs cmd on a cluster node through its host's published SSH
// port: directly on this machine, through the host's SSH elsewhere.
func (s *Server) runOnNode(ctx context.Context, c *k8s.Cluster, n k8s.Node, cmd string) (string, error) {
	return s.runOnNodeFor(ctx, c, n, cmd, 30*time.Second)
}

// runOnNodeFor is runOnNode for a command that may run longer.
func (s *Server) runOnNodeFor(ctx context.Context, c *k8s.Cluster, n k8s.Node, cmd string, timeout time.Duration) (string, error) {
	node, err := s.resolveNode(n.Host)
	if err != nil {
		return "", err
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(n.SSHPort)))
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var conn net.Conn
	if node.IsLocal() {
		var d net.Dialer
		conn, err = d.DialContext(dctx, "tcp", addr)
	} else {
		conn, err = docker.DialThroughSSH(dctx, node.SSHHost, node.Password, addr)
	}
	if err != nil {
		return "", fmt.Errorf("reaching %s: %w", n.VM, err)
	}
	return k8s.Run(dctx, conn, c, n, cmd)
}

// handleClusterKubeconfig downloads a cluster's kubeconfig, pointed at an
// address the user can reach. It gives full control of the cluster.
// requestHost is the name or address the browser asked for, no port.
func requestHost(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		return h
	}
	return r.Host
}

func (s *Server) handleClusterKubeconfig(w http.ResponseWriter, r *http.Request) {
	e, err := s.findCluster(r.Context(), r.PathValue("name"), r.URL.Query().Get("owner"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	c := e.c
	if c.APIHost == "" && e.owner != "" {
		if owner, err := s.resolveNode(e.owner); err == nil {
			c.APIHost = sshHostName(owner.SSHHost)
		}
	}
	var server string
	if c.Network == vm.LocalIPNetworkName {
		server = "https://" + net.JoinHostPort(c.Server().Address, "6443")
	} else {
		host := c.APIHost
		if host == "" {
			host = "127.0.0.1"
			if s.auth != nil {
				host = requestHost(r)
			}
		}
		server = "https://" + net.JoinHostPort(host, strconv.Itoa(int(c.APIPort)))
	}
	kc, err := k8s.Kubeconfig(c, server)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", `attachment; filename="`+c.Name+`.kubeconfig.yaml"`)
	w.Write([]byte(kc))
}

// handleDeleteCluster removes a cluster's node VMs with their disks, its
// own network and its file.
func (s *Server) handleDeleteCluster(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	c, err := k8s.Load(s.configPath, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if !s.clusterJobs.begin(name) {
		http.Error(w, "cluster "+name+" is busy", http.StatusConflict)
		return
	}
	if c, err = k8s.Load(s.configPath, name); err != nil {
		s.clusterJobs.forget(name)
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	fail := func(msg string) {
		s.clusterJobs.endWith(name, errors.New(msg), "")
		http.Error(w, msg, http.StatusInternalServerError)
	}
	// A closed tab must not leave half a cluster.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
	defer cancel()
	var problems []string
	for _, n := range c.Nodes {
		node, err := s.resolveNode(n.Host)
		if err != nil {
			problems = append(problems, n.VM+": "+err.Error())
			continue
		}
		cli, err := s.clients.Get(node.Name, node.SSHHost, node.Password)
		if err != nil {
			problems = append(problems, n.VM+": "+err.Error())
			continue
		}
		if err := removeNodeVM(ctx, cli, node, c.Name, n.VM); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) > 0 {
		fail("not everything was removed: " + strings.Join(problems, "; "))
		return
	}
	if c.Network != vm.LocalIPNetworkName {
		err := vm.UpdateNetworks(vm.NetworksPath(s.configPath), func(nets []vm.Network) ([]vm.Network, error) {
			return slices.DeleteFunc(nets, func(n vm.Network) bool { return n.Name == c.Network && !n.Builtin }), nil
		})
		if err != nil {
			fail(err.Error())
			return
		}
	}
	if err := k8s.Remove(s.configPath, name); err != nil {
		fail(err.Error())
		return
	}
	s.clusterJobs.forget(name)
	w.WriteHeader(http.StatusNoContent)
}
