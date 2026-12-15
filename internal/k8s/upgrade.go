package k8s

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// SnapshotPrefix marks the disk snapshots an upgrade takes, so the next
// upgrade knows which ones it may delete.
const SnapshotPrefix = "k3s-"

// parseVersion splits v1.34.2+k3s1 into its four numbers.
func parseVersion(v string) ([4]int, bool) {
	var out [4]int
	if ValidateVersion(v) != nil {
		return out, false
	}
	core, k3s, _ := strings.Cut(strings.TrimPrefix(v, "v"), "+k3s")
	parts := append(strings.Split(core, "."), k3s)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func newer(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// NextVersions are the versions a cluster on current may upgrade to: the
// newest patch of its own minor and the newest of the next minor, from
// k3s's channels (id "v1.34" -> its newest version). Kubernetes supports
// moving one minor at a time.
func NextVersions(current string, channels map[string]string) []string {
	cur, ok := parseVersion(current)
	if !ok {
		return nil
	}
	var out []string
	for _, minor := range []int{cur[1], cur[1] + 1} {
		v := channels[fmt.Sprintf("v%d.%d", cur[0], minor)]
		if p, ok := parseVersion(v); ok && p[0] == cur[0] && p[1] == minor && newer(p, cur) {
			out = append(out, v)
		}
	}
	return out
}

// SnapshotName is the disk snapshot taken before upgrading from version.
func SnapshotName(version string) string {
	return SnapshotPrefix + strings.ReplaceAll(version, "+", "-")
}

// UpgradeCommand swaps the node's k3s binary for version's (checked against
// k3s's published checksums) and restarts k3s. The systemd unit and its
// arguments stay as the installer wrote them.
func UpgradeCommand(n Node, version string) (string, error) {
	if err := ValidateVersion(version); err != nil {
		return "", err
	}
	unit := "k3s"
	switch n.Role {
	case RoleServer:
	case RoleAgent:
		unit = "k3s-agent"
	default:
		return "", fmt.Errorf("unknown role %q", n.Role)
	}
	url := "https://github.com/k3s-io/k3s/releases/download/" + strings.ReplaceAll(version, "+", "%2B")
	fail := func(msg string) string { return " || { echo '" + msg + "' >&2; exit 1; }; " }
	return "d=$(mktemp -d) && cd $d" + fail("no temporary folder") +
		"curl -sfL --retry 5 -o k3s '" + url + "/k3s' && curl -sfL --retry 5 -o sums '" + url + "/sha256sum-amd64.txt'" +
		fail("could not download k3s "+version+" from github.com") +
		"echo \"$(awk '$2 == \"k3s\" {print $1}' sums)  k3s\" | sha256sum -c --quiet >/dev/null 2>&1" +
		fail("the downloaded k3s does not match its published checksum") +
		"sudo install -m 755 k3s /usr/local/bin/k3s" + fail("could not install the new k3s binary") +
		"cd / && rm -rf $d; sudo systemctl restart " + unit + fail("k3s did not restart"), nil
}

// NextAgentName is the first <cluster>-agentN no node has.
func NextAgentName(c *Cluster) string {
	used := map[string]bool{}
	for _, n := range c.Nodes {
		used[n.VM] = true
	}
	for i := 1; ; i++ {
		name := fmt.Sprintf("%s-agent%d", c.Name, i)
		if !used[name] {
			return name
		}
	}
}

// NextAddress is the address after the highest node address in the same
// /24, or "" when there is none left.
func NextAddress(c *Cluster) string {
	var ips []net.IP
	for _, n := range c.Nodes {
		if ip := net.ParseIP(n.Address).To4(); ip != nil {
			ips = append(ips, ip)
		}
	}
	if len(ips) == 0 {
		return ""
	}
	sort.Slice(ips, func(i, j int) bool { return string(ips[i]) < string(ips[j]) })
	last := ips[len(ips)-1]
	if last[3] >= 254 {
		return ""
	}
	next := net.IPv4(last[0], last[1], last[2], last[3]+1)
	return next.String()
}
