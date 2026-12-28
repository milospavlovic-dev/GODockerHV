package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	"dockerhv/internal/docker"
	"dockerhv/internal/host"
	"dockerhv/internal/vm"
)

// handleListSharedAddresses returns this host's shared addresses and the
// VMs that can have one.
func (s *Server) handleListSharedAddresses(w http.ResponseWriter, r *http.Request) {
	type member struct {
		Name    string `json:"name"`
		IP      string `json:"ip"`
		Running bool   `json:"running"`
	}
	resp := struct {
		Addresses []docker.SharedAddress `json:"addresses"`
		VMs       []member               `json:"vms"`
	}{[]docker.SharedAddress{}, []member{}}

	_, cli, err := s.localNode()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	list, err := docker.SharedAddresses(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp.Addresses = append(resp.Addresses, list...)
	ids, err := docker.VMIdentities(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, id := range ids {
		if id.LocalIP != "" {
			resp.VMs = append(resp.VMs, member{id.Name, id.LocalIP, id.Running})
		}
	}
	slices.SortFunc(resp.VMs, func(a, b member) int { return strings.Compare(a.Name, b.Name) })
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleSetSharedAddress adds a shared address, or changes the VMs and the
// name of one that is there.
func (s *Server) handleSetSharedAddress(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string   `json:"name"`
		VMs  []string `json:"vms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	a := docker.SharedAddress{IP: r.PathValue("ip"), Name: strings.TrimSpace(body.Name), VMs: body.VMs}
	if err := vm.ValidateSharedAddress(a); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	node, cli, err := s.localNode()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	vms, err := docker.ListVMs(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	gateway, err := sharedGateway(a, vms)
	if err != nil {
		writeStatusError(w, err)
		return
	}
	ifaces, err := host.LocalIfaces()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	uplink, err := host.FindUplink(net.ParseIP(a.IP), net.ParseIP(gateway), ifaces)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	list, err := docker.SharedAddresses(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	known := slices.ContainsFunc(list, func(o docker.SharedAddress) bool { return o.IP == a.IP })
	if !known && host.AddressInUse(net.ParseIP(a.IP), uplink.Iface) {
		http.Error(w, fmt.Sprintf("%s answers on %s, outside the VMs: the address is already taken on the network", a.IP, uplink.Iface), http.StatusConflict)
		return
	}

	// Not cut short when the browser goes away: a half-replaced helper
	// would leave every Local IP VM without its routes.
	ctx := context.WithoutCancel(r.Context())
	if err := s.ensureNetdOn(ctx, cli, node, ""); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := docker.SetSharedAddress(ctx, cli, a); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteSharedAddress(w http.ResponseWriter, r *http.Request) {
	ip := r.PathValue("ip")
	node, cli, err := s.localNode()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	list, err := docker.SharedAddresses(r.Context(), cli)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !slices.ContainsFunc(list, func(a docker.SharedAddress) bool { return a.IP == ip }) {
		http.Error(w, "no shared address "+ip, http.StatusNotFound)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if err := s.ensureNetdOn(ctx, cli, node, ""); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := docker.RemoveSharedAddress(ctx, cli, ip); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sharedGateway checks a's VMs against the host's: each on "Local IP", all
// with the same gateway, which it returns, and none of the host's VMs with
// a's address as its own.
func sharedGateway(a docker.SharedAddress, vms []docker.VM) (string, error) {
	byName := map[string]docker.VM{}
	for _, v := range vms {
		byName[v.Name] = v
		if v.LocalIP == a.IP {
			return "", statusError{http.StatusConflict, a.IP + " is already used by VM " + v.Name}
		}
	}
	gateway := ""
	for _, name := range a.VMs {
		v, ok := byName[name]
		if !ok {
			return "", statusError{http.StatusBadRequest, "no VM " + name + " on this host"}
		}
		if v.LocalIP == "" {
			return "", statusError{http.StatusBadRequest, name + " is not on '" + vm.LocalIPNetworkName + "'"}
		}
		if gateway != "" && v.LocalGW != gateway {
			return "", statusError{http.StatusBadRequest, "the VMs must have the same gateway: " + name + " has " + v.LocalGW + ", another one " + gateway}
		}
		gateway = v.LocalGW
	}
	return gateway, nil
}
