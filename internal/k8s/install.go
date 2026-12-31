package k8s

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

var versionRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+\+k3s[0-9]+$`)

var sanRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

func ValidateVersion(v string) error {
	if !versionRE.MatchString(v) {
		return fmt.Errorf("k3s version %q must look like v1.37.3+k3s1", v)
	}
	return nil
}

// ValidCertName says whether s can be a name in the server's certificate.
func ValidCertName(s string) bool { return sanRE.MatchString(s) }

// InstallCommand is the shell command cloud-init runs on a node's first
// boot: k3s's official installer, pinned to the cluster's version. Every
// value is checked first: the command runs as root in the guest.
func InstallCommand(c *Cluster, n Node, iface string, sans []string) (string, error) {
	if err := ValidateVersion(c.Version); err != nil {
		return "", err
	}
	if !regexp.MustCompile(`^[0-9a-f]{16,128}$`).MatchString(c.Token) {
		return "", fmt.Errorf("bad join token")
	}
	if net.ParseIP(n.Address).To4() == nil {
		return "", fmt.Errorf("node address %q is not IPv4", n.Address)
	}
	if !regexp.MustCompile(`^[a-z0-9]{1,15}$`).MatchString(iface) {
		return "", fmt.Errorf("bad interface name %q", iface)
	}
	// A for loop exits with its last command's status (sleep), so the test
	// after it is what stops the install when every try failed.
	fetch := "for i in $(seq 1 30); do curl -sfL https://get.k3s.io -o /root/k3s-install.sh.part && mv /root/k3s-install.sh.part /root/k3s-install.sh && break; sleep 10; done; [ -s /root/k3s-install.sh ]"
	env := fmt.Sprintf("INSTALL_K3S_VERSION='%s' K3S_TOKEN='%s'", c.Version, c.Token)
	args := []string{"--node-ip", n.Address, "--flannel-iface", iface}
	switch n.Role {
	case RoleServer:
		args = append([]string{"server"}, args...)
		args = append(args, "--write-kubeconfig-mode", "0600")
		for _, s := range sans {
			if !sanRE.MatchString(s) {
				return "", fmt.Errorf("bad certificate name %q", s)
			}
			args = append(args, "--tls-san", s)
		}
	case RoleAgent:
		server := c.Server().Address
		if net.ParseIP(server).To4() == nil {
			return "", fmt.Errorf("the cluster has no server address")
		}
		env += fmt.Sprintf(" K3S_URL='https://%s:6443'", server)
		args = append([]string{"agent"}, args...)
	default:
		return "", fmt.Errorf("unknown role %q", n.Role)
	}
	return fetch + " && " + env + " sh /root/k3s-install.sh " + strings.Join(args, " "), nil
}

// Kubeconfig turns the kubeconfig k3s wrote on the server into one for the
// user: the server address they can reach, and the cluster's name instead
// of "default" (so it merges with other kubeconfigs).
func Kubeconfig(c *Cluster, server string) (string, error) {
	if c.Kubeconfig == "" {
		return "", fmt.Errorf("cluster %s has no kubeconfig yet", c.Name)
	}
	out := strings.ReplaceAll(c.Kubeconfig, "https://127.0.0.1:6443", server)
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		switch t {
		case "name: default", "cluster: default", "user: default", "- name: default":
			l = strings.Replace(l, "default", c.Name, 1)
		case "current-context: default":
			l = "current-context: " + c.Name
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n"), nil
}
