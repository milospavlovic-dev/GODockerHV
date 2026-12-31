package host

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// DefaultRoute returns the interface and gateway of this machine's IPv4
// default route, or "" and nil if there is none.
func DefaultRoute() (string, net.IP) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return "", nil
	}
	defer f.Close()
	return parseDefaultRoute(bufio.NewScanner(f))
}

func parseDefaultRoute(sc *bufio.Scanner) (string, net.IP) {
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" { // a VPN's 0.0.0.0/1 has another mask
			continue
		}
		v, err := strconv.ParseUint(f[2], 16, 32)
		if err != nil {
			continue
		}
		gw := make(net.IP, 4)
		binary.LittleEndian.PutUint32(gw, uint32(v))
		return f[0], gw
	}
	return "", nil
}

// RemoteNetScript prints what NetInfo needs from a remote host, in the
// order ParseRemoteNet reads it: hostname, /proc/net/route and the IPv4
// addresses.
const RemoteNetScript = `hostname; printf '\001'; cat /proc/net/route; printf '\001'; ip -o -4 addr show`

// ParseRemoteNet turns RemoteNetScript's output into the hostname, the
// host's interfaces (filtered like LocalIfaces) and its default route.
func ParseRemoteNet(raw string) (hostname string, ifaces []Iface, defIface string, gw net.IP, err error) {
	parts := strings.Split(raw, remoteInfoSep)
	if len(parts) != 3 {
		return "", nil, "", nil, fmt.Errorf("unexpected remote network output (%d fields, want 3)", len(parts))
	}
	hostname = strings.TrimSpace(parts[0])
	defIface, gw = parseDefaultRoute(bufio.NewScanner(strings.NewReader(parts[1])))
	for _, line := range strings.Split(parts[2], "\n") {
		// "2: enp1s0    inet 192.168.1.7/24 brd ... scope global enp1s0"
		f := strings.Fields(line)
		if len(f) < 4 || f[2] != "inet" {
			continue
		}
		name := strings.TrimSuffix(f[1], ":")
		if name == "lo" || skipIfaceName(name) {
			continue
		}
		ip, ipn, perr := net.ParseCIDR(f[3])
		if perr != nil || ip.To4() == nil {
			continue
		}
		ifaces = append(ifaces, Iface{Name: name, Addr: ip.To4(), Net: &net.IPNet{IP: ipn.IP.To4(), Mask: ipn.Mask}})
	}
	return hostname, ifaces, defIface, gw, nil
}
