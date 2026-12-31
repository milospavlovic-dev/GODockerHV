package netd

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// lipChain decides what may leave the routed bridge: only the Local IP
// VMs' own and shared addresses, each only through its own uplink.
// Everything else a guest sends (another LAN address, a Docker-range or any
// other made-up source) is dropped; without it Docker's own FORWARD rules
// pass anything coming from the bridge, and the host's loose rp_filter
// (often all=2, which outranks a stricter per-interface value) doesn't stop
// it either. It is netd's own chain, so netd alone decides its order, which
// the shared DOCKER-USER (rules inserted at the top) can't promise.
const lipChain = "GODOCKERHV-LIP"

// ChainWanted lists lipChain's rules as `iptables -S` prints them. guests
// says that a Local IP VM runs, also one left out of entries (its uplink is
// down): the bridge stays closed then, only without a way out for that VM.
// The guests' traffic among themselves comes here only on a host whose
// bridges go through iptables (br_netfilter, which Kubernetes turns on).
func ChainWanted(entries []Entry, guests bool, bridge string) []string {
	if len(entries) == 0 && !guests {
		return nil
	}
	var ls []string
	for _, e := range entries {
		ls = append(ls, fmt.Sprintf("-A %s -s %s/32 -o %s -j RETURN", lipChain, e.IP, e.Uplink.Iface),
			fmt.Sprintf("-A %s -s %s/32 -o %s -j RETURN", lipChain, e.IP, bridge))
	}
	sort.Strings(ls)
	return append(slices.Compact(ls), "-A "+lipChain+" -j DROP")
}

// ParseChain keeps the rule lines of `iptables -S GODOCKERHV-LIP`.
func ParseChain(out string) []string {
	var ls []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "-A "+lipChain+" ") {
			ls = append(ls, line)
		}
	}
	return ls
}

// ChainExists says whether `iptables -S` output declares lipChain.
func ChainExists(out string) bool {
	return slices.Contains(strings.Split(out, "\n"), "-N "+lipChain)
}

// PlanChain returns the commands that make lipChain hold want, in the
// order `iptables -S` prints it (so the next pass sees no change). A
// changed chain gets a DROP on top first, then loses its old rules from
// below it, then gets the RETURNs inserted above the remaining DROP: at no
// step does the chain let through what it shouldn't (a guest may lose a
// packet or two). A failed command must stop the rest (RunChainPlan).
func PlanChain(want, have []string, exists bool) [][]string {
	if slices.Equal(want, have) && (exists || len(want) == 0) {
		return nil
	}
	var cmds [][]string
	switch {
	case !exists:
		cmds = append(cmds, []string{"iptables", "-N", lipChain})
	case len(want) == 0:
		return append(cmds, []string{"iptables", "-F", lipChain})
	}
	if !exists {
		cmds = append(cmds, chainArgs("-A", want[len(want)-1]))
	} else {
		cmds = append(cmds, chainArgs("-I", want[len(want)-1], "1"))
		for range have {
			cmds = append(cmds, []string{"iptables", "-D", lipChain, "2"})
		}
	}
	for i := len(want) - 2; i >= 0; i-- {
		cmds = append(cmds, chainArgs("-I", want[i], "1"))
	}
	return cmds
}

func chainArgs(verb, line string, pos ...string) []string {
	args := append([]string{"iptables", verb, lipChain}, pos...)
	return append(args, strings.Fields(strings.TrimPrefix(line, "-A "+lipChain+" "))...)
}
