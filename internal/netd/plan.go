// Package netd keeps the host side of "Local IP" VMs in step with the
// running containers: a /32 route onto the routed Docker bridge, proxy ARP,
// a per-uplink routing table so replies leave through the VM's own network,
// and DOCKER-USER rules. It runs as root in a host-network container (see
// docker.EnsureNetd); nothing it sets survives a reboot or a firewall
// reload, so it re-applies everything on every pass instead of assuming.
//
// Ownership: routes carry protocol routeProto, rules use priority rulePref,
// tables are tableBase+1…, iptables rules carry the comment iptComment,
// and the chain lipChain is netd's alone. Anything with those marks that
// is not wanted is removed; nothing else is ever touched.
package netd

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"dockerhv/internal/host"
)

const (
	routeProto = "211"
	rulePref   = "7100"
	tableBase  = 7100
	maxTables  = 98
	iptChain   = "DOCKER-USER"
	iptComment = "godockerhv-netd"
)

// Entry is one address netd routes to the bridge: a running "Local IP"
// VM's own, or one its VMs share (sharedEntries).
type Entry struct {
	Name    string
	IP      net.IP
	Gateway net.IP
	Uplink  host.Uplink
}

type route struct {
	Table, Dst, Dev, Via string
}

type rule struct {
	From, Table string
}

// Owned is what netd finds on the host carrying its own marks.
type Owned struct {
	Routes      []route
	Rules       []rule
	IPTables    []string // full "-A DOCKER-USER ..." lines as iptables -S prints them
	Chain       []string // lipChain's rules; ChainExists says whether it exists at all
	ChainExists bool
}

type desired struct {
	routes   []route
	rules    []rule
	iptables []string
}

func wanted(entries []Entry, guests bool, bridge string) (desired, error) {
	var d desired
	type uplinkKey struct{ iface, subnet, gw string }
	var keys []uplinkKey
	seen := map[uplinkKey]bool{}
	for _, e := range entries {
		k := uplinkKey{e.Uplink.Iface, e.Uplink.Subnet.String(), e.Gateway.String()}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].iface+keys[i].subnet+keys[i].gw < keys[j].iface+keys[j].subnet+keys[j].gw
	})
	if len(keys) > maxTables {
		return d, fmt.Errorf("%d uplink/gateway pairs, at most %d supported", len(keys), maxTables)
	}
	tableOf := map[uplinkKey]string{}
	for i, k := range keys {
		t := strconv.Itoa(tableBase + 1 + i)
		tableOf[k] = t
		d.routes = append(d.routes,
			route{Table: t, Dst: "default", Dev: k.iface, Via: k.gw},
			route{Table: t, Dst: k.subnet, Dev: k.iface},
		)
	}
	for _, e := range entries {
		ip := e.IP.String()
		k := uplinkKey{e.Uplink.Iface, e.Uplink.Subnet.String(), e.Gateway.String()}
		d.routes = append(d.routes, route{Table: "main", Dst: ip, Dev: bridge})
		d.rules = append(d.rules, rule{From: ip, Table: tableOf[k]})
		d.iptables = append(d.iptables,
			fmt.Sprintf("-A %s -d %s/32 -i %s -o %s -m comment --comment %s -j ACCEPT", iptChain, ip, e.Uplink.Iface, bridge, iptComment),
		)
	}
	if len(entries) > 0 || guests {
		d.iptables = append(d.iptables, fmt.Sprintf("-A %s -i %s -m comment --comment %s -j %s", iptChain, bridge, iptComment, lipChain))
	}
	return d, nil
}

func routeArgs(verb string, r route) []string {
	args := []string{"ip", "-4", "route", verb, r.Dst}
	if r.Via != "" {
		args = append(args, "via", r.Via)
	}
	return append(args, "dev", r.Dev, "table", r.Table, "proto", routeProto)
}

func ruleArgs(verb string, r rule) []string {
	return []string{"ip", "-4", "rule", verb, "pref", rulePref, "from", r.From, "lookup", r.Table}
}

func iptArgs(verb, line string) []string {
	return append([]string{"iptables", verb, iptChain}, strings.Fields(strings.TrimPrefix(line, "-A "+iptChain+" "))...)
}

// Plan returns the commands that turn owned into what entries need:
// removals first (rules before the routes they point at), then additions.
// guests is as for ChainWanted.
func Plan(entries []Entry, guests bool, bridge string, owned Owned) ([][]string, error) {
	d, err := wanted(entries, guests, bridge)
	if err != nil {
		return nil, err
	}
	var cmds [][]string

	wantRule := map[rule]bool{}
	for _, r := range d.rules {
		wantRule[r] = true
	}
	haveRule := map[rule]bool{}
	for _, r := range owned.Rules {
		haveRule[r] = true
		if !wantRule[r] {
			cmds = append(cmds, ruleArgs("del", r))
		}
	}
	wantIpt := map[string]bool{}
	for _, l := range d.iptables {
		wantIpt[l] = true
	}
	haveIpt := map[string]bool{}
	for _, l := range owned.IPTables {
		haveIpt[l] = true
		if !wantIpt[l] {
			cmds = append(cmds, iptArgs("-D", l))
		}
	}
	wantRoute := map[route]bool{}
	for _, r := range d.routes {
		wantRoute[r] = true
	}
	haveRoute := map[route]bool{}
	for _, r := range owned.Routes {
		haveRoute[r] = true
		if !wantRoute[r] {
			cmds = append(cmds, routeArgs("del", r))
		}
	}

	for _, r := range d.routes {
		if !haveRoute[r] {
			cmds = append(cmds, routeArgs("replace", r))
		}
	}
	for _, r := range d.rules {
		if !haveRule[r] {
			cmds = append(cmds, ruleArgs("add", r))
		}
	}
	for _, l := range d.iptables {
		if !haveIpt[l] {
			cmds = append(cmds, iptArgs("-I", l))
		}
	}
	return cmds, nil
}

// ParseRoutes reads `ip -4 route show table all proto <routeProto>` output.
func ParseRoutes(out string) []route {
	var rs []route
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		r := route{Dst: f[0], Table: "main"}
		for i := 1; i+1 < len(f); i++ {
			switch f[i] {
			case "dev":
				r.Dev = f[i+1]
			case "via":
				r.Via = f[i+1]
			case "table":
				r.Table = f[i+1]
			}
		}
		rs = append(rs, r)
	}
	return rs
}

// ParseRules reads `ip -4 rule show pref <rulePref>` output.
func ParseRules(out string) []rule {
	var rs []rule
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		var r rule
		for i := 0; i+1 < len(f); i++ {
			switch f[i] {
			case "from":
				r.From = f[i+1]
			case "lookup":
				r.Table = f[i+1]
			}
		}
		if r.From != "" && r.Table != "" {
			rs = append(rs, r)
		}
	}
	return rs
}

// ParseIPTables keeps the lines of `iptables -S DOCKER-USER` netd owns.
func ParseIPTables(out string) []string {
	var ls []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "-A "+iptChain+" ") && strings.Contains(line, "--comment "+iptComment+" ") {
			ls = append(ls, line)
		}
	}
	return ls
}

// SysctlWanted lists the per-interface settings the entries need, keyed
// "<iface>/<param>": proxy ARP on each uplink and on the bridge, and loose
// reverse-path filtering on an uplink that has strict (1) — with several
// host networks a reply from the VM's gateway can arrive on an interface
// the main table would not route back through. current reads a setting;
// state holds the originals netd already replaced.
func SysctlWanted(entries []Entry, bridge string, current func(key string) (string, bool), state map[string]string) map[string]string {
	w := map[string]string{}
	if len(entries) == 0 {
		return w
	}
	w[bridge+"/proxy_arp"] = "1"
	// The kernel uses the higher of conf/all and the interface's value.
	all, _ := current("all/rp_filter")
	for _, e := range entries {
		w[e.Uplink.Iface+"/proxy_arp"] = "1"
		key := e.Uplink.Iface + "/rp_filter"
		if _, ours := state[key]; ours {
			w[key] = "2"
		} else if v, ok := current(key); ok && (v == "1" || v == "0" && all == "1") {
			w[key] = "2"
		}
	}
	return w
}

// SysctlWrite is one value to write to /proc/sys/net/ipv4/conf/<key>.
type SysctlWrite struct {
	Key, Value string
}

// PlanSysctls returns the writes that apply wanted and put back the
// originals of settings no longer wanted, plus the new state (originals of
// what netd is holding changed). A setting that already had the wanted
// value is not recorded, so netd never resets something the admin set.
func PlanSysctls(want map[string]string, current func(key string) (string, bool), state map[string]string) ([]SysctlWrite, map[string]string) {
	next := map[string]string{}
	var writes []SysctlWrite
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cur, ok := current(k)
		if !ok {
			continue
		}
		if orig, ours := state[k]; ours {
			next[k] = orig
		} else if cur != want[k] {
			next[k] = cur
		}
		if cur != want[k] {
			writes = append(writes, SysctlWrite{k, want[k]})
		}
	}
	old := make([]string, 0, len(state))
	for k := range state {
		old = append(old, k)
	}
	sort.Strings(old)
	for _, k := range old {
		if _, still := want[k]; still {
			continue
		}
		if cur, ok := current(k); ok && cur != state[k] {
			writes = append(writes, SysctlWrite{k, state[k]})
		}
	}
	return writes, next
}
