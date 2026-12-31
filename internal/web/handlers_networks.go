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
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/host"
	"dockerhv/internal/vm"
)

// handleListNetworks returns every configured network, "Docker" (the
// built-in default meaning "no extra NIC") always first.
func (s *Server) handleListNetworks(w http.ResponseWriter, r *http.Request) {
	nets := vm.LoadNetworks(vm.NetworksPath(s.configPath))
	if name := r.URL.Query().Get("node"); name != "" {
		node, err := s.resolveNode(name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if nets, err = s.nodeNetworks(r.Context(), node); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(nets)
}

// handleCreateNetwork adds a new named virtual network. The mcast
// address/port are supplied by the caller (the dashboard prefills a
// suggestion, but the user can edit it) rather than auto-allocated here.
func (s *Server) handleCreateNetwork(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		McastAddr string `json:"mcast_addr"`
		McastPort int    `json:"mcast_port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" || body.McastAddr == "" || body.McastPort == 0 {
		http.Error(w, "name, mcast_addr and mcast_port are required", http.StatusBadRequest)
		return
	}
	if err := vm.ValidateName(body.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := vm.ValidateMcastAddr(body.McastAddr); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := vm.ValidateMcastPort(body.McastPort); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.EqualFold(body.Name, "Docker") || strings.EqualFold(body.Name, vm.LANNetworkName) {
		http.Error(w, "'"+body.Name+"' is reserved for a built-in network", http.StatusBadRequest)
		return
	}

	err := vm.UpdateNetworks(vm.NetworksPath(s.configPath), func(nets []vm.Network) ([]vm.Network, error) {
		for _, n := range nets {
			if strings.EqualFold(n.Name, body.Name) {
				return nil, statusError{http.StatusBadRequest, "a network named '" + body.Name + "' already exists"}
			}
			if n.McastAddr == body.McastAddr && n.McastPort == body.McastPort {
				return nil, statusError{http.StatusBadRequest, "that multicast address/port is already used by network '" + n.Name + "'"}
			}
		}
		return append(nets, vm.Network{Name: body.Name, McastAddr: body.McastAddr, McastPort: body.McastPort}), nil
	})
	if err != nil {
		writeStatusError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteNetwork removes a custom network, refusing to touch a
// built-in entry ("Docker" or "Local network") or a network any VM is
// still assigned to (the caller must reassign those VMs back to "Docker"
// first).
func (s *Server) handleDeleteNetwork(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	netsPath := vm.NetworksPath(s.configPath)
	nets := vm.LoadNetworks(netsPath)
	var target *vm.Network
	for i := range nets {
		if nets[i].Name == name {
			target = &nets[i]
			break
		}
	}
	if target == nil {
		http.Error(w, "network '"+name+"' not found", http.StatusNotFound)
		return
	}
	if target.Builtin {
		http.Error(w, "built-in networks cannot be deleted", http.StatusBadRequest)
		return
	}

	var inUse []string
	for _, n := range vm.LoadNodes(s.configPath, s.vmsDir) {
		cli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
		if err != nil {
			continue // unreachable node — can't check it, don't block the delete on that alone
		}
		vms, err := docker.ListVMs(r.Context(), cli)
		if err != nil {
			continue
		}
		for _, v := range vms {
			req, err := vm.LoadMeta(r.Context(), cli, n, v.Name)
			if err == nil && req.Network == name {
				inUse = append(inUse, v.Name)
			}
		}
	}
	if len(inUse) > 0 {
		http.Error(w, "still assigned to: "+strings.Join(inUse, ", "), http.StatusConflict)
		return
	}

	err := vm.UpdateNetworks(netsPath, func(nets []vm.Network) ([]vm.Network, error) {
		return slices.DeleteFunc(nets, func(n vm.Network) bool { return n.Name == name && !n.Builtin }), nil
	})
	if err != nil {
		writeStatusError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetVMNetwork reassigns an existing (stopped) VM to a different
// network by merging the new Network name onto its saved vm.json and
// recreating the container — same remove+recreate shape as handleModifyVM.
func (s *Server) handleSetVMNetwork(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	node, cli, err := s.resolveVMNode(r, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	unlock, err := s.holdVM(r.Context(), node, cli, name, "change")
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	defer unlock()

	req, err := vm.LoadMeta(r.Context(), cli, node, name)
	if err != nil {
		http.Error(w, "no saved config for "+name+": "+err.Error(), http.StatusNotFound)
		return
	}

	var body struct {
		Network  string       `json:"network"`
		LocalIPs []vm.LocalIP `json:"local_ips"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.Name = name
	req.Network = body.Network

	var uplink host.Uplink
	var remoteExe string
	if body.Network == vm.LocalIPNetworkName {
		if len(body.LocalIPs) > 0 {
			req.LocalIPs = body.LocalIPs
		}
		var status int
		if uplink, remoteExe, status, err = s.prepareLocalIP(r.Context(), node, cli, name, req.LocalIPs); err != nil {
			http.Error(w, err.Error(), status)
			return
		}
	}

	if status, err := s.recreateStoppedVM(r.Context(), cli, node, req); err != nil {
		http.Error(w, err.Error(), status)
		return
	}

	resp := map[string]string{"name": name}
	if body.Network == vm.LocalIPNetworkName {
		if err := s.ensureNetdOn(r.Context(), cli, node, remoteExe); err != nil {
			http.Error(w, "VM saved, but the helper on "+node.Name+" did not start: "+err.Error(), http.StatusInternalServerError)
			return
		}
		saved, err := vm.LoadMeta(r.Context(), cli, node, name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		ones, _ := uplink.Subnet.Mask.Size()
		resp["mac"] = saved.NetworkMAC
		resp["ip"] = saved.LocalIPs[0].IP
		resp["prefix"] = strconv.Itoa(ones)
		resp["netmask"] = net.IP(uplink.Subnet.Mask).String()
		resp["gateway"] = saved.LocalIPs[0].Gateway
		resp["uplink"] = uplink.Iface
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// prepareLocalIP checks that a VM may take ips on node: the host must run
// GODockerHV if it is remote (its netd runs that host's own binary), and
// the address must pass checkLocalIP. remoteExe is that binary.
func (s *Server) prepareLocalIP(ctx context.Context, node vm.Node, cli *client.Client, name string, ips []vm.LocalIP) (host.Uplink, string, int, error) {
	var remoteExe string
	if !node.IsLocal() {
		dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		exe, ok := vm.DiscoverBinary(dctx, node.SSHHost, node.Password)
		cancel()
		if !ok {
			return host.Uplink{}, "", http.StatusBadRequest, fmt.Errorf("'%s' on %s needs GODockerHV installed there (its netd runs that host's own binary)", vm.LocalIPNetworkName, node.Name)
		}
		remoteExe = exe
	}
	if len(ips) == 0 {
		return host.Uplink{}, "", http.StatusBadRequest, fmt.Errorf("'%s' needs an IP address and a gateway", vm.LocalIPNetworkName)
	}
	uplink, status, err := s.checkLocalIP(ctx, node, cli, name, ips)
	return uplink, remoteExe, status, err
}

// ensureNetdOn starts or refreshes node's netd for Local IP VMs. remoteExe
// is the binary of the GODockerHV on a remote node, looked up when "". A
// closed tab doesn't stop it: the VM is saved already and needs its routes.
func (s *Server) ensureNetdOn(ctx context.Context, cli *client.Client, node vm.Node, remoteExe string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if !node.IsLocal() {
		if remoteExe == "" {
			exe, ok := vm.DiscoverBinary(ctx, node.SSHHost, node.Password)
			if !ok {
				return fmt.Errorf("'%s' needs GODockerHV installed on %s", vm.LocalIPNetworkName, node.Name)
			}
			remoteExe = exe
		}
		return docker.EnsureRemoteNetd(ctx, cli, node.SSHHost, node.Password, remoteExe)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return docker.EnsureNetd(ctx, cli, exe, s.version)
}

// checkLocalIP refuses an address outside the host's networks, one another
// VM already has, or one something on the network already answers for. For
// a remote node the interfaces and the neighbour check are that host's,
// read over SSH.
func (s *Server) checkLocalIP(ctx context.Context, node vm.Node, cli *client.Client, name string, ips []vm.LocalIP) (host.Uplink, int, error) {
	if err := vm.ValidateLocalIPs(ips); err != nil {
		return host.Uplink{}, http.StatusBadRequest, err
	}
	ip, gw := net.ParseIP(ips[0].IP), net.ParseIP(ips[0].Gateway)
	ifaces, err := nodeIfaces(ctx, node)
	if err != nil {
		return host.Uplink{}, http.StatusInternalServerError, err
	}
	uplink, err := host.FindUplink(ip, gw, ifaces)
	if err != nil {
		if !node.IsLocal() {
			err = fmt.Errorf("%s: %w", node.Name, err)
		}
		return host.Uplink{}, http.StatusBadRequest, err
	}
	others, err := docker.ContainersWithLocalIP(ctx, cli, ips[0].IP)
	if err != nil {
		return host.Uplink{}, http.StatusInternalServerError, err
	}
	for _, o := range others {
		if o != name {
			return host.Uplink{}, http.StatusConflict, fmt.Errorf("%s is already used by VM %s", ips[0].IP, o)
		}
	}
	shared, err := docker.SharedAddresses(ctx, cli)
	if err != nil {
		return host.Uplink{}, http.StatusInternalServerError, err
	}
	for _, a := range shared {
		if a.IP == ips[0].IP {
			return host.Uplink{}, http.StatusConflict, fmt.Errorf("%s is a shared address of %s", a.IP, strings.Join(a.VMs, ", "))
		}
	}
	var inUse bool
	if node.IsLocal() {
		inUse = host.AddressInUse(ip, uplink.Iface)
	} else {
		script, err := host.RemoteAddressInUseScript(ip, uplink.Iface)
		if err != nil {
			return host.Uplink{}, http.StatusInternalServerError, err
		}
		sshCtx, cancel := context.WithTimeout(ctx, 30*time.Second) // the script alone takes up to 12 s
		out, err := docker.RunSSHCommand(sshCtx, node.SSHHost, node.Password, script)
		cancel()
		if err != nil {
			return host.Uplink{}, http.StatusInternalServerError, fmt.Errorf("checking %s from %s: %w", ips[0].IP, node.Name, err)
		}
		inUse = host.NeighInUse(out)
	}
	if inUse {
		return host.Uplink{}, http.StatusConflict, fmt.Errorf("%s answers on %s of %s: the address is already taken on the network", ips[0].IP, uplink.Iface, node.Name)
	}
	return uplink, 0, nil
}

// nodeIfaces lists a node's network interfaces; a remote node's are read
// over SSH.
func nodeIfaces(ctx context.Context, node vm.Node) ([]host.Iface, error) {
	if node.IsLocal() {
		return host.LocalIfaces()
	}
	sshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	raw, err := docker.RunSSHCommand(sshCtx, node.SSHHost, node.Password, host.RemoteNetScript)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("reading %s's network: %w", node.Name, err)
	}
	_, ifaces, _, _, err := host.ParseRemoteNet(raw)
	if err != nil {
		return nil, fmt.Errorf("reading %s's network: %w", node.Name, err)
	}
	return ifaces, nil
}

// handleNetworkMap returns what the dashboard's network map needs about
// the local host beyond /api/vms and /api/networks: its LAN addresses and
// default route; for a remote node, read over SSH.
func (s *Server) handleNetworkMap(w http.ResponseWriter, r *http.Request) {
	type addr struct {
		Iface string `json:"iface"`
		IP    string `json:"ip"`
		CIDR  string `json:"cidr"`
	}
	resp := struct {
		Hostname string `json:"hostname"`
		Addrs    []addr `json:"addrs"`
		Iface    string `json:"default_iface,omitempty"`
		Gateway  string `json:"gateway,omitempty"`
	}{Addrs: []addr{}}
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var ifaces []host.Iface
	var defIface string
	var gw net.IP
	if node.IsLocal() {
		resp.Hostname, _ = os.Hostname()
		ifaces, _ = host.LocalIfaces()
		defIface, gw = host.DefaultRoute()
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		raw, err := docker.RunSSHCommand(ctx, node.SSHHost, node.Password, host.RemoteNetScript)
		if err != nil {
			http.Error(w, fmt.Sprintf("reading %s's network: %v", node.Name, err), http.StatusInternalServerError)
			return
		}
		if resp.Hostname, ifaces, defIface, gw, err = host.ParseRemoteNet(raw); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	for _, i := range ifaces {
		ones, _ := i.Net.Mask.Size()
		resp.Addrs = append(resp.Addrs, addr{Iface: i.Name, IP: i.Addr.String(), CIDR: fmt.Sprintf("%s/%d", i.Net.IP, ones)})
	}
	if gw != nil {
		resp.Iface, resp.Gateway = defIface, gw.String()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// nodeNetworks is the networks a VM on node may use: this app's own, plus on
// a remote host the custom networks that host's own GODockerHV made.
func (s *Server) nodeNetworks(ctx context.Context, node vm.Node) ([]vm.Network, error) {
	nets := vm.LoadConfig(s.configPath).Networks
	if node.IsLocal() {
		return nets, nil
	}
	remote, err := vm.RemoteNetworks(ctx, node.SSHHost, node.Password)
	if err != nil {
		return nil, fmt.Errorf("reading the networks of %s: %w", node.Name, err)
	}
	return vm.MergeNetworks(nets, remote), nil
}

// statusError is an error a handler answers with its own status code.
type statusError struct {
	status int
	msg    string
}

func (e statusError) Error() string { return e.msg }

// writeStatusError answers err with its statusError code, 500 otherwise.
func writeStatusError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var se statusError
	if errors.As(err, &se) {
		status = se.status
	}
	http.Error(w, err.Error(), status)
}
