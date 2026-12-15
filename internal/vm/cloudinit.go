package vm

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// CloudInit is what a cloud-image VM's first boot needs besides vm.json.
// It is never saved: the password hash only goes into the seed.
type CloudInit struct {
	PasswordHash  string
	LocalIPPrefix int      // the host network's prefix length, for Local IP
	DNS           string   // for Local IP; empty = the gateway
	ExtraSSHKeys  []string // more keys for the user (a cluster's own key)
	RunCmd        []string // shell commands run once at the end of first boot
	HostKeyPriv   string   // the guest's ed25519 SSH host key (OpenSSH PEM), so its fingerprint is known in advance
	HostKeyPub    string
}

// slirpMAC is QEMU's default MAC for net0, which the templates give no MAC.
const slirpMAC = "52:54:00:12:34:56"

var cloudUserRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

var sshKeyRE = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+={0,3}( [ -~]{0,200})?$`)

// ValidateCloudUser checks the guest user name written into user-data.
func ValidateCloudUser(user string) error {
	if !cloudUserRE.MatchString(user) || user == "root" {
		return fmt.Errorf("user name %q must be lower-case letters, digits, _ or -, start with a letter, and not be root", user)
	}
	return nil
}

// ValidateSSHKey checks one public key line for authorized_keys.
func ValidateSSHKey(key string) error {
	if !sshKeyRE.MatchString(key) {
		return fmt.Errorf("SSH key must be one public key line (ssh-ed25519 / ssh-rsa / ecdsa-…), as in a .pub file")
	}
	return nil
}

// ValidateCloudAddress checks a static address with prefix (10.77.0.11/24)
// for the VM's custom network.
func ValidateCloudAddress(addr string) error {
	ip, _, err := net.ParseCIDR(addr)
	if err != nil || ip.To4() == nil {
		return fmt.Errorf("address %q must be an IPv4 address with its prefix, like 10.77.0.11/24", addr)
	}
	return nil
}

func validateCloud(req CreateRequest) error {
	if req.CloudImage == "" {
		if req.CloudUser != "" || req.CloudSSHKey != "" || req.CloudAddress != "" {
			return fmt.Errorf("cloud settings need a cloud image")
		}
		return nil
	}
	img, err := LookupCloudImage(req.CloudImage)
	if err != nil {
		return err
	}
	if req.OSType != "Linux" {
		return fmt.Errorf("cloud images are Linux only")
	}
	if gb, err := diskGB(req.DiskSize); err != nil || gb < img.MinGB {
		return fmt.Errorf("%s needs a disk of at least %d GB", img.Name, img.MinGB)
	}
	if err := ValidateCloudUser(req.CloudUser); err != nil {
		return err
	}
	if req.CloudSSHKey != "" {
		if err := ValidateSSHKey(req.CloudSSHKey); err != nil {
			return err
		}
	}
	if req.CloudAddress != "" {
		if err := ValidateCloudAddress(req.CloudAddress); err != nil {
			return err
		}
	}
	return nil
}

var clusterNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// ValidateClusterName checks a k8s cluster's name: it becomes part of its
// node VMs' names and host names.
func ValidateClusterName(name string) error {
	if !clusterNameRE.MatchString(name) {
		return fmt.Errorf("cluster name %q must be lower-case letters, digits or -, start with a letter, at most 31 characters", name)
	}
	return nil
}

func validateClusterFields(req CreateRequest) error {
	if req.Cluster == "" {
		if req.ClusterRole != "" || req.PortK8sAPI != 0 {
			return fmt.Errorf("cluster settings need a cluster name")
		}
		return nil
	}
	if err := ValidateClusterName(req.Cluster); err != nil {
		return err
	}
	if req.ClusterRole != "server" && req.ClusterRole != "agent" {
		return fmt.Errorf("cluster role %q must be server or agent", req.ClusterRole)
	}
	switch req.K8sAPIHostIP {
	case "", "127.0.0.1", "0.0.0.0":
	default:
		return fmt.Errorf("k8s API address %q must be 127.0.0.1 or 0.0.0.0", req.K8sAPIHostIP)
	}
	return nil
}

func diskGB(size string) (int, error) {
	if err := ValidateDiskSize(size); err != nil {
		return 0, err
	}
	unit := strings.ToUpper(size[len(size)-1:])
	num := size
	if unit >= "A" && unit <= "Z" {
		num = size[:len(size)-1]
	} else {
		unit = ""
	}
	n, err := strconv.Atoi(num)
	if err != nil {
		return 0, err
	}
	switch unit {
	case "T":
		return n * 1024, nil
	case "G":
		return n, nil
	case "M":
		return n / 1024, nil
	case "K", "":
		return 0, nil
	}
	return n, nil
}

// cloudHostname turns a VM name into a valid host name.
func cloudHostname(name string) string {
	h := strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(name))
	h = strings.Trim(h, "-")
	if h == "" {
		h = "vm"
	}
	return h
}

// CloudSeedFiles builds the NoCloud seed (meta-data, user-data,
// network-config). user-data is JSON after the #cloud-config line: YAML is
// a superset of JSON, so no value can break out of its field.
func CloudSeedFiles(req CreateRequest, ci CloudInit) (map[string][]byte, error) {
	if err := validateCloud(req); err != nil {
		return nil, err
	}
	if req.CloudImage == "" {
		return nil, fmt.Errorf("not a cloud-image VM")
	}
	if req.CloudSSHKey == "" && ci.PasswordHash == "" && len(ci.ExtraSSHKeys) == 0 {
		return nil, fmt.Errorf("give an SSH key, a password, or both")
	}
	host := cloudHostname(req.Name)

	meta, err := json.Marshal(map[string]string{"instance-id": req.UUID, "local-hostname": host})
	if err != nil {
		return nil, err
	}

	user := map[string]any{
		"name":   req.CloudUser,
		"sudo":   "ALL=(ALL) NOPASSWD:ALL",
		"shell":  "/bin/bash",
		"groups": []string{"sudo"},
	}
	keys := []string{}
	if req.CloudSSHKey != "" {
		keys = append(keys, req.CloudSSHKey)
	}
	for _, k := range ci.ExtraSSHKeys {
		if err := ValidateSSHKey(k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	if len(keys) > 0 {
		user["ssh_authorized_keys"] = keys
	}
	if ci.PasswordHash != "" {
		user["hashed_passwd"] = ci.PasswordHash
		user["lock_passwd"] = false
	}
	ud := map[string]any{
		"hostname":          host,
		"users":             []any{user},
		"ssh_pwauth":        ci.PasswordHash != "",
		"package_update":    true,
		"packages":          []string{"qemu-guest-agent"},
		"disable_root":      true,
		"preserve_hostname": false,
	}
	runcmd := [][]string{{"systemctl", "enable", "--now", "qemu-guest-agent"}}
	for _, c := range ci.RunCmd {
		runcmd = append(runcmd, []string{"sh", "-c", c})
	}
	ud["runcmd"] = runcmd
	if ci.HostKeyPriv != "" {
		ud["ssh_deletekeys"] = true
		ud["ssh_genkeytypes"] = []string{}
		ud["ssh_keys"] = map[string]string{"ed25519_private": ci.HostKeyPriv, "ed25519_public": ci.HostKeyPub}
	}
	udJSON, err := json.Marshal(ud)
	if err != nil {
		return nil, err
	}

	netcfg, err := cloudNetworkConfig(req, ci)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"meta-data":      append(meta, '\n'),
		"user-data":      append([]byte("#cloud-config\n"), append(udJSON, '\n')...),
		"network-config": netcfg,
	}, nil
}

func cloudNetworkConfig(req CreateRequest, ci CloudInit) ([]byte, error) {
	slirp := map[string]any{"match": map[string]string{"macaddress": slirpMAC}, "dhcp4": true}
	eths := map[string]any{"slirp": slirp}
	switch {
	case req.Network == LocalIPNetworkName:
		if len(req.LocalIPs) == 0 || ci.LocalIPPrefix <= 0 || ci.LocalIPPrefix > 32 {
			return nil, fmt.Errorf("%q needs an address, a gateway and the host network's prefix", LocalIPNetworkName)
		}
		lip := req.LocalIPs[0]
		dns := ci.DNS
		if dns == "" {
			dns = lip.Gateway
		}
		if net.ParseIP(dns).To4() == nil {
			return nil, fmt.Errorf("DNS server %q is not an IPv4 address", dns)
		}
		// The guest leaves only through its own gateway: SLIRP keeps only
		// the published ports, no route and no DNS.
		slirp["dhcp4-overrides"] = map[string]bool{"use-routes": false, "use-dns": false}
		eths["lan0"] = map[string]any{
			"match":       map[string]string{"macaddress": strings.ToLower(req.NetworkMAC)},
			"set-name":    "lan0",
			"addresses":   []string{lip.IP + "/" + strconv.Itoa(ci.LocalIPPrefix)},
			"routes":      []any{map[string]string{"to": "default", "via": lip.Gateway}},
			"nameservers": map[string]any{"addresses": []string{dns}},
		}
	case req.Network == LANNetworkName:
		slirp["dhcp4-overrides"] = map[string]int{"route-metric": 500}
		eths["lan0"] = map[string]any{
			"match":    map[string]string{"macaddress": strings.ToLower(req.NetworkMAC)},
			"set-name": "lan0",
			"dhcp4":    true,
		}
	case req.NetworkMAC != "" && req.CloudAddress != "":
		eths["net1"] = map[string]any{
			"match":     map[string]string{"macaddress": strings.ToLower(req.NetworkMAC)},
			"set-name":  "net1",
			"addresses": []string{req.CloudAddress},
		}
	}
	b, err := json.Marshal(map[string]any{"version": 2, "ethernets": eths})
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
