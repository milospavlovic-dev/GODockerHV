package vm

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"dockerhv/internal/docker"
)

// nameRE matches VM and network names: what Docker itself accepts for a
// container/network name, minus the leading non-alphanumeric it also
// technically allows — kept simple since nothing here needs it. Names flow
// unescaped into start.sh (see render.StartScript), so this is the only
// thing standing between a wizard submission and shell injection.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// diskSizeRE matches qemu-img's own size grammar (a number with an optional
// K/M/G/T suffix) — anything else can't be a valid disk size anyway, and
// rejecting it here keeps it out of the shell command it's spliced into.
var diskSizeRE = regexp.MustCompile(`^[0-9]+[KMGTkmgt]?$`)

var macRE = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)

// isoFilenameRE matches a bare filename (no directory separators, no "..")
// — ISOFiles are spliced unescaped into start.sh
// inside double quotes as "file=/iso_repo/{{.File}},..." (see the -drive
// lines of linux/windows.start.tpl), so the set must stay free of
// $ ` " \ (shell) and of "," (qemu's option separator). Spaces are fine
// only because of those quotes.
var isoFilenameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,254}$`)

var uuidRE = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)

// sshHostRE matches an optional "user@" prefix, a hostname, and an optional
// ":port" — the shape connhelper/ssh.ParseURL expects after we prefix it
// with "ssh://". connhelper itself builds the ssh argv safely (a "--"
// separates flags from the host, so even a leading "-" can't be interpreted
// as an ssh flag), but this still rejects nonsense input with a clear error
// before it ever reaches that machinery.
var sshHostRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*@)?[A-Za-z0-9][A-Za-z0-9_.-]*(:[0-9]{1,5})?$`)

func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("name %q must match %s", name, nameRE.String())
	}
	return nil
}

func ValidateDiskSize(size string) error {
	if !diskSizeRE.MatchString(size) {
		return fmt.Errorf("disk size %q must be a number with an optional K/M/G/T suffix", size)
	}
	return nil
}

func ValidateMAC(mac string) error {
	if !macRE.MatchString(mac) {
		return fmt.Errorf("MAC address %q is not in the form aa:bb:cc:dd:ee:ff", mac)
	}
	return nil
}

func ValidateUUID(uuid string) error {
	if !uuidRE.MatchString(uuid) {
		return fmt.Errorf("UUID %q is not a valid RFC 4122 UUID", uuid)
	}
	return nil
}

func ValidateISOFilename(name string) error {
	if !isoFilenameRE.MatchString(name) {
		return fmt.Errorf("filename %q must be a bare filename with no path separators", name)
	}
	return nil
}

// ValidateResources rejects a zero or negative CPU/RAM figure: those end up
// in start.sh's -smp/-m flags, where qemu only fails on them at the next
// start, long after Modify has already replaced the working container.
func ValidateResources(cores, threads, ramGB int) error {
	if cores < 1 || threads < 1 || ramGB < 1 {
		return fmt.Errorf("cores (%d), threads (%d) and RAM (%d GB) must all be at least 1", cores, threads, ramGB)
	}
	return nil
}

func ValidateSSHHost(host string) error {
	if !sshHostRE.MatchString(host) {
		return fmt.Errorf("ssh_host %q must be [user@]host[:port]", host)
	}
	return nil
}

// ValidateMcastAddr requires a multicast IPv4 address — it's spliced
// unescaped into start.sh's qemu -netdev socket,mcast= flag, same as the
// name/size fields above. QEMU's socket netdev takes IPv4 only, so an IPv6
// group would leave every VM on that network unable to start.
func ValidateMcastAddr(addr string) error {
	ip := net.ParseIP(addr)
	if ip == nil || ip.To4() == nil || ip.To4().String() != addr || !ip.IsMulticast() {
		return fmt.Errorf("mcast_addr %q is not a multicast IPv4 address (224.0.0.0-239.255.255.255)", addr)
	}
	return nil
}

// ValidateMcastPort keeps the port qemu's -netdev socket,mcast=addr:port
// gets a real UDP port; outside that range the VM never starts.
func ValidateMcastPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("mcast_port %d is not a port number (1-65535)", port)
	}
	return nil
}

// ValidateLocalIPs requires each entry to be a plain IPv4 address and
// gateway. They never reach start.sh, but they become container labels that
// internal/netd turns into ip/iptables arguments as root on the host. Only
// one entry for now: one NIC per network, more NICs come later.
func ValidateLocalIPs(ips []LocalIP) error {
	if len(ips) > 1 {
		return fmt.Errorf("only one Local IP address per VM is supported")
	}
	for _, l := range ips {
		for _, a := range []string{l.IP, l.Gateway} {
			ip := net.ParseIP(a)
			if ip == nil || ip.To4() == nil || a != ip.To4().String() {
				return fmt.Errorf("%q is not an IPv4 address", a)
			}
			if !ip.IsGlobalUnicast() {
				return fmt.Errorf("%s is not a unicast host address", a)
			}
		}
	}
	return nil
}

// ValidateSharedAddress checks an address several Local IP VMs share. Like
// a VM's own it becomes ip/iptables arguments run by netd as root on the
// host.
func ValidateSharedAddress(a docker.SharedAddress) error {
	ip := net.ParseIP(a.IP)
	if ip == nil || ip.To4() == nil || a.IP != ip.To4().String() {
		return fmt.Errorf("%q is not an IPv4 address", a.IP)
	}
	if !ip.IsGlobalUnicast() {
		return fmt.Errorf("%s is not a unicast host address", a.IP)
	}
	if len([]rune(a.Name)) > 60 || strings.ContainsFunc(a.Name, unicode.IsControl) {
		return fmt.Errorf("the name must be at most 60 characters, on one line")
	}
	if len(a.VMs) == 0 {
		return fmt.Errorf("choose the VMs that share %s", a.IP)
	}
	return nil
}

// ValidateCreateRequest checks every field of req that render.StartScript
// splices unescaped into start.sh's shell commands. Called once at the API
// boundary (handleCreateVM) so nothing attacker-controlled reaches
// vm.Create/render.StartScript unvalidated — an empty UUID/NetworkMAC is
// left for Create's own generator, so only non-empty values are checked.
func ValidateCreateRequest(req CreateRequest) error {
	if err := ValidateName(req.Name); err != nil {
		return err
	}
	if err := ValidateDiskSize(req.DiskSize); err != nil {
		return err
	}
	if err := ValidateResources(req.Cores, req.Threads, req.RAMGB); err != nil {
		return err
	}
	for _, size := range req.ExtraDiskSizes {
		if err := ValidateDiskSize(size); err != nil {
			return err
		}
	}
	if err := ValidateExtraDiskIndex(req.ExtraDiskIndex, len(req.ExtraDiskSizes)); err != nil {
		return err
	}
	if req.UUID != "" {
		if err := ValidateUUID(req.UUID); err != nil {
			return err
		}
	}
	if req.NetworkMAC != "" {
		if err := ValidateMAC(req.NetworkMAC); err != nil {
			return err
		}
	}
	if err := ValidateLocalIPs(req.LocalIPs); err != nil {
		return err
	}
	if err := ValidateAutostart(req.AutostartOrder, req.AutostartDelay); err != nil {
		return err
	}
	if err := ValidateStackLinks(req.StackLinks); err != nil {
		return err
	}
	if err := ValidateStackPorts(req.StackPorts); err != nil {
		return err
	}
	if req.PortK8sAPI != 0 && slices.Contains(req.StackPorts, 6443) {
		return fmt.Errorf("port 6443 is the cluster's API, which is already open: remove it from the ports for stacks")
	}
	if len(req.StackLinks) > 0 && req.Network == LocalIPNetworkName {
		return fmt.Errorf("a VM on %q leaves only through its own gateway, so it cannot be on a stack's network", LocalIPNetworkName)
	}
	for _, f := range req.ISOFiles {
		if err := ValidateISOFilename(f); err != nil {
			return err
		}
	}
	if err := validateClusterFields(req); err != nil {
		return err
	}
	return validateCloud(req)
}

// MaxAutostartDelay caps the wait after one VM before the next starts.
const MaxAutostartDelay = 3600

func ValidateAutostart(order, delay int) error {
	if order < 0 || order > 999 {
		return fmt.Errorf("autostart order %d out of range 0-999", order)
	}
	if delay < 0 || delay > MaxAutostartDelay {
		return fmt.Errorf("autostart delay %d s out of range 0-%d", delay, MaxAutostartDelay)
	}
	return nil
}
