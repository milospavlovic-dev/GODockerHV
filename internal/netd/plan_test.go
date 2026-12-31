package netd

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"dockerhv/internal/host"
)

func entry(t *testing.T, name, ip, gw, iface, subnet string) Entry {
	t.Helper()
	_, n, err := net.ParseCIDR(subnet)
	if err != nil {
		t.Fatalf("parsing %s: %v", subnet, err)
	}
	return Entry{Name: name, IP: net.ParseIP(ip).To4(), Gateway: net.ParseIP(gw).To4(), Uplink: host.Uplink{Iface: iface, Subnet: n}}
}

func joined(cmds [][]string) []string {
	var out []string
	for _, c := range cmds {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestPlanFromScratchAddsRouteRuleAndFirewall(t *testing.T) {
	e := entry(t, "DEB", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	cmds, err := Plan([]Entry{e}, false, "dhv-routed", Owned{})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	got := joined(cmds)
	for _, want := range []string{
		"ip -4 route replace 192.168.1.11 dev dhv-routed table main proto 211",
		"ip -4 route replace default via 192.168.1.1 dev eth0 table 7101 proto 211",
		"ip -4 route replace 192.168.1.0/24 dev eth0 table 7101 proto 211",
		"ip -4 rule add pref 7100 from 192.168.1.11 lookup 7101",
		"iptables -I DOCKER-USER -d 192.168.1.11/32 -i eth0 -o dhv-routed -m comment --comment godockerhv-netd -j ACCEPT",
		"iptables -I DOCKER-USER -i dhv-routed -m comment --comment godockerhv-netd -j GODOCKERHV-LIP",
	} {
		if !contains(got, want) {
			t.Errorf("missing %q in\n%s", want, strings.Join(got, "\n"))
		}
	}
	if len(got) != 6 {
		t.Errorf("got %d commands, want 6", len(got))
	}
}

func TestPlanIsQuietWhenHostAlreadyMatches(t *testing.T) {
	e := entry(t, "DEB", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	owned := Owned{
		Routes: ParseRoutes("192.168.1.11 dev dhv-routed scope link \n" +
			"default via 192.168.1.1 dev eth0 table 7101 \n" +
			"192.168.1.0/24 dev eth0 table 7101 scope link \n"),
		Rules: ParseRules("7100:\tfrom 192.168.1.11 lookup 7101\n"),
		IPTables: ParseIPTables("-N DOCKER-USER\n" +
			"-A DOCKER-USER -d 192.168.1.11/32 -i eth0 -o dhv-routed -m comment --comment godockerhv-netd -j ACCEPT\n" +
			"-A DOCKER-USER -i dhv-routed -m comment --comment godockerhv-netd -j GODOCKERHV-LIP\n" +
			"-A DOCKER-USER -j RETURN\n"),
	}
	cmds, err := Plan([]Entry{e}, false, "dhv-routed", owned)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(cmds) != 0 {
		t.Errorf("expected no commands, got\n%s", strings.Join(joined(cmds), "\n"))
	}
}

func TestPlanRemovesEverythingOfAStoppedVMFirst(t *testing.T) {
	owned := Owned{
		Routes:   ParseRoutes("192.168.1.11 dev dhv-routed scope link \ndefault via 192.168.1.1 dev eth0 table 7101 \n"),
		Rules:    ParseRules("7100:\tfrom 192.168.1.11 lookup 7101\n"),
		IPTables: ParseIPTables("-A DOCKER-USER -d 192.168.1.11/32 -i eth0 -o dhv-routed -m comment --comment godockerhv-netd -j ACCEPT\n"),
	}
	cmds, err := Plan(nil, false, "dhv-routed", owned)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	got := joined(cmds)
	want := []string{
		"ip -4 rule del pref 7100 from 192.168.1.11 lookup 7101",
		"iptables -D DOCKER-USER -d 192.168.1.11/32 -i eth0 -o dhv-routed -m comment --comment godockerhv-netd -j ACCEPT",
		"ip -4 route del 192.168.1.11 dev dhv-routed table main proto 211",
		"ip -4 route del default via 192.168.1.1 dev eth0 table 7101 proto 211",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPlanSharesOneTablePerUplinkAndGateway(t *testing.T) {
	es := []Entry{
		entry(t, "A", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24"),
		entry(t, "B", "192.168.1.12", "192.168.1.1", "eth0", "192.168.1.0/24"),
		entry(t, "C", "10.20.0.7", "10.20.0.1", "vlan20", "10.20.0.0/16"),
	}
	cmds, err := Plan(es, false, "dhv-routed", Owned{})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	got := joined(cmds)
	for _, want := range []string{
		"ip -4 rule add pref 7100 from 192.168.1.11 lookup 7101",
		"ip -4 rule add pref 7100 from 192.168.1.12 lookup 7101",
		"ip -4 rule add pref 7100 from 10.20.0.7 lookup 7102",
		"ip -4 route replace default via 10.20.0.1 dev vlan20 table 7102 proto 211",
	} {
		if !contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestParseIPTablesIgnoresForeignRules(t *testing.T) {
	got := ParseIPTables("-N DOCKER-USER\n-A DOCKER-USER -j RETURN\n-A DOCKER-USER -s 10.0.0.0/8 -m comment --comment admin -j DROP\n")
	if len(got) != 0 {
		t.Errorf("foreign rules parsed as owned: %v", got)
	}
}

func fakeSysctl(vals map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vals[k]
		return v, ok
	}
}

func TestSysctlsRecordOriginalAndRestoreIt(t *testing.T) {
	e := entry(t, "DEB", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	host := map[string]string{"eth0/proxy_arp": "0", "eth0/rp_filter": "1", "dhv-routed/proxy_arp": "1"}
	cur := fakeSysctl(host)

	want := SysctlWanted([]Entry{e}, "dhv-routed", cur, nil)
	writes, state := PlanSysctls(want, cur, nil)
	if len(writes) != 2 {
		t.Errorf("got writes %v, want proxy_arp and rp_filter on eth0", writes)
	}
	if state["eth0/proxy_arp"] != "0" || state["eth0/rp_filter"] != "1" {
		t.Errorf("originals not recorded: %v", state)
	}
	if _, ok := state["dhv-routed/proxy_arp"]; ok {
		t.Errorf("a value that was already right must not be recorded")
	}

	host["eth0/proxy_arp"], host["eth0/rp_filter"] = "1", "2"
	want = SysctlWanted([]Entry{e}, "dhv-routed", cur, state)
	writes, state2 := PlanSysctls(want, cur, state)
	if len(writes) != 0 || state2["eth0/rp_filter"] != "1" {
		t.Errorf("steady state: writes %v, state %v", writes, state2)
	}

	writes, state3 := PlanSysctls(SysctlWanted(nil, "dhv-routed", cur, state2), cur, state2)
	if len(writes) != 2 || len(state3) != 0 {
		t.Errorf("last VM gone: writes %v, state %v", writes, state3)
	}
	for _, w := range writes {
		if w.Value != map[string]string{"eth0/proxy_arp": "0", "eth0/rp_filter": "1"}[w.Key] {
			t.Errorf("restored %s=%s", w.Key, w.Value)
		}
	}
}

func TestSysctlsLeaveLooseOrOffRPFilterAlone(t *testing.T) {
	e := entry(t, "DEB", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	for _, v := range []string{"0", "2"} {
		want := SysctlWanted([]Entry{e}, "dhv-routed", fakeSysctl(map[string]string{"eth0/rp_filter": v}), nil)
		if _, ok := want["eth0/rp_filter"]; ok {
			t.Errorf("rp_filter=%s should not be touched", v)
		}
	}
}

func TestBridgeChainLetsOutOnlyGuestAddressesThroughTheirUplink(t *testing.T) {
	es := []Entry{
		entry(t, "a", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24"),
		entry(t, "b", "10.0.5.20", "10.0.5.1", "eth1", "10.0.5.0/24"),
	}
	want := ChainWanted(es, false, "dhv-routed")
	if want[len(want)-1] != "-A GODOCKERHV-LIP -j DROP" {
		t.Fatalf("the chain doesn't end in DROP: %q", want)
	}
	for _, l := range []string{
		"-A GODOCKERHV-LIP -s 192.168.1.11/32 -o eth0 -j RETURN",
		"-A GODOCKERHV-LIP -s 10.0.5.20/32 -o eth1 -j RETURN",
	} {
		if !slices.Contains(want, l) {
			t.Errorf("missing %q in %q", l, want)
		}
	}

	got := oneString(PlanChain(want, nil, false))
	if !strings.HasPrefix(got, "iptables -N GODOCKERHV-LIP\niptables -A GODOCKERHV-LIP -j DROP\n") {
		t.Errorf("a new chain isn't created DROP first:\n%s", got)
	}
	if cmds := PlanChain(want, want, true); len(cmds) != 0 {
		t.Errorf("an unchanged chain is touched:\n%s", oneString(cmds))
	}
	got = oneString(PlanChain(ChainWanted(es[:1], false, "dhv-routed"), want, true))
	if !strings.HasPrefix(got, "iptables -I GODOCKERHV-LIP 1 -j DROP\n") || strings.Contains(got, "10.0.5.20") {
		t.Errorf("a changed chain isn't rebuilt DROP first without the stopped VM:\n%s", got)
	}
	if got := oneString(PlanChain(nil, want, true)); got != "iptables -F GODOCKERHV-LIP" {
		t.Errorf("with no VMs left the chain should only be emptied, got:\n%s", got)
	}
	if cmds := PlanChain(nil, nil, false); len(cmds) != 0 {
		t.Errorf("no VMs and no chain: nothing to do, got:\n%s", oneString(cmds))
	}
}

func oneString(cmds [][]string) string {
	return strings.Join(joined(cmds), "\n")
}

// applyChain plays PlanChain's commands on a chain the way iptables does,
// checking after each one that the chain still ends in DROP.
func applyChain(t *testing.T, chain []string, exists bool, cmds [][]string) []string {
	t.Helper()
	for _, c := range cmds {
		verb, rest := c[1], c[3:]
		switch verb {
		case "-N":
			exists = true
		case "-F":
			chain = nil
		case "-A":
			chain = append(chain, "-A "+lipChain+" "+strings.Join(rest, " "))
		case "-I":
			pos, err := strconv.Atoi(rest[0])
			if err != nil {
				pos = 1 // iptables -I without a position inserts at the top
			} else {
				rest = rest[1:]
			}
			chain = slices.Insert(chain, pos-1, "-A "+lipChain+" "+strings.Join(rest, " "))
		case "-D":
			pos, _ := strconv.Atoi(rest[0])
			chain = slices.Delete(chain, pos-1, pos)
		default:
			t.Fatalf("unexpected command %q", c)
		}
		if exists && len(chain) > 0 && !slices.Contains(chain, "-A "+lipChain+" -j DROP") {
			t.Errorf("after %q the chain lets everything through: %q", strings.Join(c, " "), chain)
		}
	}
	return chain
}

func TestBridgeChainSettlesAfterOnePassAndNeverOpens(t *testing.T) {
	a := entry(t, "a", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	b := entry(t, "b", "10.0.5.20", "10.0.5.1", "eth1", "10.0.5.0/24")
	c := entry(t, "c", "10.0.5.30", "10.0.5.1", "eth1", "10.0.5.0/24")
	var chain []string
	exists := false
	for _, es := range [][]Entry{{a, b}, {a, b, c}, {b}, {a, c}} {
		want := ChainWanted(es, false, "dhv-routed")
		chain = applyChain(t, chain, exists, PlanChain(want, chain, exists))
		exists = true
		if !slices.Equal(chain, want) {
			t.Errorf("chain %q, want %q", chain, want)
		}
		if cmds := PlanChain(want, chain, true); len(cmds) != 0 {
			t.Errorf("the next pass changes a chain that is already right:\n%s", oneString(cmds))
		}
	}
}

func TestChainExistsReadsTheWholeTable(t *testing.T) {
	out := "-P FORWARD DROP\n-N DOCKER-USER\n-N GODOCKERHV-LIP\n-A GODOCKERHV-LIP -j DROP\n-A DOCKER-USER -j RETURN\n"
	if !ChainExists(out) {
		t.Errorf("the chain declared with -N was not found")
	}
	if got := ParseChain(out); len(got) != 1 || got[0] != "-A GODOCKERHV-LIP -j DROP" {
		t.Errorf("ParseChain over the whole table = %q", got)
	}
	if ChainExists("-N DOCKER-USER\n-A DOCKER-USER -j GODOCKERHV-LIPX\n") {
		t.Errorf("a chain that is not declared was found")
	}
}

func TestBridgeStaysClosedForAGuestWithoutAnUplink(t *testing.T) {
	want := ChainWanted(nil, true, "dhv-routed")
	if !slices.Equal(want, []string{"-A GODOCKERHV-LIP -j DROP"}) {
		t.Fatalf("chain = %v, want only the DROP", want)
	}
	jump := "-A DOCKER-USER -i dhv-routed -m comment --comment godockerhv-netd -j GODOCKERHV-LIP"
	cmds, err := Plan(nil, true, "dhv-routed", Owned{IPTables: []string{jump}, Chain: want, ChainExists: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(cmds) != 0 {
		t.Errorf("the jump to the chain is changed: %v", joined(cmds))
	}
	if got := ChainWanted(nil, false, "dhv-routed"); got != nil {
		t.Errorf("chain without any guest = %v, want none", got)
	}
}

func TestSysctlsLoosenAnUplinkUnderAStrictHost(t *testing.T) {
	e := entry(t, "DEB", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	cur := fakeSysctl(map[string]string{"all/rp_filter": "1", "eth0/rp_filter": "0"})
	want := SysctlWanted([]Entry{e}, "dhv-routed", cur, nil)
	if want["eth0/rp_filter"] != "2" {
		t.Errorf("rp_filter = %q under all=1, want 2", want["eth0/rp_filter"])
	}
	if _, state := PlanSysctls(want, cur, nil); state["eth0/rp_filter"] != "0" {
		t.Errorf("original not recorded: %v", state)
	}
}

func TestChainLetsGuestsReachEachOther(t *testing.T) {
	e := entry(t, "DEB", "192.168.1.11", "192.168.1.1", "eth0", "192.168.1.0/24")
	want := []string{
		"-A GODOCKERHV-LIP -s 192.168.1.11/32 -o dhv-routed -j RETURN",
		"-A GODOCKERHV-LIP -s 192.168.1.11/32 -o eth0 -j RETURN",
		"-A GODOCKERHV-LIP -j DROP",
	}
	if got := ChainWanted([]Entry{e}, false, "dhv-routed"); !slices.Equal(got, want) {
		t.Errorf("ChainWanted = %v, want %v", got, want)
	}
}
