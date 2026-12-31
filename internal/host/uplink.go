package host

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Iface is one IPv4 address of a host network interface.
type Iface struct {
	Name string
	Addr net.IP
	Net  *net.IPNet
}

// Uplink is where a "Local IP" guest address lives on the host: the
// interface whose subnet contains it, and that subnet.
type Uplink struct {
	Iface  string
	Subnet *net.IPNet
}

// LocalIfaces lists the IPv4 addresses on this machine's interfaces,
// skipping loopback, Docker's own bridges/veths and WiFi (proxy ARP for a
// foreign address over 802.11 is dropped by most access points).
func LocalIfaces() ([]Iface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("listing host interfaces: %w", err)
	}
	var out []Iface
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 || skipIface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			out = append(out, Iface{Name: ifc.Name, Addr: ipn.IP.To4(), Net: &net.IPNet{IP: ipn.IP.Mask(ipn.Mask).To4(), Mask: ipn.Mask}})
		}
	}
	return out, nil
}

func skipIface(name string) bool {
	return skipIfaceName(name) || isWireless(name)
}

// skipIfaceName is the part of skipIface that needs no /sys lookup, so it
// also applies to a remote host's interfaces.
func skipIfaceName(name string) bool {
	for _, p := range []string{"docker", "br-", "veth", "dhv-", "virbr", "tap", "tun", "wg"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// FindUplink picks the host interface whose subnet contains ip and checks
// that ip/gateway make sense there: both inside that subnet, neither the
// network nor the broadcast address, ip is not one of the host's own
// addresses and differs from the gateway.
func FindUplink(ip, gateway net.IP, ifaces []Iface) (Uplink, error) {
	ip, gateway = ip.To4(), gateway.To4()
	if ip == nil || gateway == nil {
		return Uplink{}, fmt.Errorf("IP and gateway must both be IPv4 addresses")
	}
	if ip.Equal(gateway) {
		return Uplink{}, fmt.Errorf("IP %s is the same as the gateway", ip)
	}
	var match *Iface
	for i := range ifaces {
		if ifaces[i].Addr.Equal(ip) {
			return Uplink{}, fmt.Errorf("%s is this machine's own address on %s", ip, ifaces[i].Name)
		}
		// Networks may overlap: the most specific one wins, as in routing.
		if ifaces[i].Net.Contains(ip) && (match == nil || prefixLen(ifaces[i]) > prefixLen(*match)) {
			match = &ifaces[i]
		}
	}
	if match == nil {
		var nets []string
		for _, f := range ifaces {
			nets = append(nets, f.Net.String()+" ("+f.Name+")")
		}
		return Uplink{}, fmt.Errorf("%s is not in any network of this machine; available: %s", ip, strings.Join(nets, ", "))
	}
	if !match.Net.Contains(gateway) {
		return Uplink{}, fmt.Errorf("gateway %s is not in %s, the network of %s", gateway, match.Net, ip)
	}
	ones, bits := match.Net.Mask.Size()
	if bits-ones >= 2 {
		bcast := make(net.IP, 4)
		for i := range bcast {
			bcast[i] = match.Net.IP[i] | ^match.Net.Mask[i]
		}
		for _, a := range []net.IP{ip, gateway} {
			if a.Equal(match.Net.IP) || a.Equal(bcast) {
				return Uplink{}, fmt.Errorf("%s is the network or broadcast address of %s", a, match.Net)
			}
		}
	}
	return Uplink{Iface: match.Name, Subnet: match.Net}, nil
}

func prefixLen(f Iface) int {
	ones, _ := f.Net.Mask.Size()
	return ones
}

// addressInUseScript pings $1 on interface $2 and prints its neighbour
// entry: an ARP reply counts even when the owner's firewall drops ICMP. An
// entry from before says nothing until the kernel has checked it again
// (DELAY and PROBE, about 8 s).
const addressInUseScript = `if ping -c 1 -W 1 -I %[2]s %[1]s >/dev/null 2>&1; then echo "lladdr answered"; exit; fi
sleep 0.1
for i in 1 2 3 4 5 6 7 8 9 10; do
  n=$(ip -4 neigh show %[1]s dev %[2]s)
  case "$n" in *STALE*|*DELAY*|*PROBE*) sleep 1;; *) break;; esac
done
printf '%%s\n' "$n"`

// AddressInUse reports whether something on iface's segment answers for ip.
func AddressInUse(ip net.IP, iface string) bool {
	script, err := RemoteAddressInUseScript(ip, iface)
	if err != nil {
		return false
	}
	out, err := exec.Command("sh", "-c", script).Output()
	return err == nil && NeighInUse(string(out))
}

var ifaceNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,15}$`)

// RemoteAddressInUseScript is AddressInUse as a shell command for a host
// reached over SSH; read its output with NeighInUse. iface comes from that
// host's own `ip` output and is spliced into the command, hence the
// allow-list.
func RemoteAddressInUseScript(ip net.IP, iface string) (string, error) {
	if ip.To4() == nil || !ifaceNameRe.MatchString(iface) {
		return "", fmt.Errorf("unexpected address %s or interface %q", ip, iface)
	}
	return fmt.Sprintf(addressInUseScript, ip.To4(), iface), nil
}

// NeighInUse reads the output of RemoteAddressInUseScript.
func NeighInUse(out string) bool {
	return neighHasLLAddr([]byte(out))
}

func neighHasLLAddr(out []byte) bool {
	return bytes.Contains(out, []byte("lladdr")) && !bytes.Contains(out, []byte("FAILED")) && !bytes.Contains(out, []byte("INCOMPLETE"))
}

func isWireless(name string) bool {
	_, err := os.Stat("/sys/class/net/" + name + "/wireless")
	return err == nil
}
