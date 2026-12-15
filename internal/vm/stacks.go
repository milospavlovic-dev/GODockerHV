package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

// RemoteStacksFolderSince is the first version whose binary has the
// stacks-folder command. Older ones would take it for a plain start of
// the dashboard.
const RemoteStacksFolderSince = "v1.13.0"

var (
	stacksDirRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]*[A-Za-z0-9._-]$`)
	stackNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
)

// ValidateStacksDir checks a Stacks folder before it becomes a bind mount
// source and, single-quoted, part of the shell commands that run docker
// compose on a remote host: no spaces or quotes, no "..", not /.
func ValidateStacksDir(dir string) error {
	if !stacksDirRe.MatchString(dir) || strings.Contains(dir, "..") || strings.Contains(dir, "//") {
		return fmt.Errorf("stacks folder must be an absolute path of letters, digits and . _ - /, not /")
	}
	return nil
}

// ValidateStackName checks a stack's name, which is its folder name under
// the Stacks folder, its compose project name (-p) and, single-quoted, part
// of the shell commands that run docker compose on a remote host.
func ValidateStackName(name string) error {
	if !stackNameRe.MatchString(name) {
		return fmt.Errorf("stack name must be 1-63 lower-case letters, digits, - or _, starting with a letter or digit")
	}
	return nil
}

// SetStacksFolder stores a node's Stacks folder: the local machine's in
// config.json, a remote host's in nodes.json.
func SetStacksFolder(configPath, vmsDir, nodeName, dir string) error {
	if nodeName == "" || nodeName == LocalNodeName {
		cfg := rawConfig(configPath)
		cfg.StacksDir = dir
		return SaveConfig(configPath, cfg)
	}
	nodes := LoadNodes(configPath, vmsDir)
	for i := range nodes {
		if nodes[i].Name == nodeName {
			nodes[i].StacksDir = dir
			return SaveNodes(configPath, nodes)
		}
	}
	return fmt.Errorf("host %q not found", nodeName)
}

// SetRemoteStacksFolder saves dir in the config.json of the GODockerHV
// installed on a remote host, so that host's own dashboard uses the same
// stacks.
func SetRemoteStacksFolder(ctx context.Context, sshHost, password string, inst Install, dir string) error {
	if err := ValidateStacksDir(dir); err != nil {
		return err
	}
	cmd := fmt.Sprintf("'%s/dockerhv' stacks-folder --config '%s/config.json' '%s'", inst.Dir, inst.Dir, dir)
	if out, err := docker.RunSSHCommand(ctx, sshHost, password, cmd); err != nil {
		return fmt.Errorf("saving the stacks folder on that host: %w %s", err, strings.TrimSpace(out))
	}
	return nil
}

// MaxStackLinks and MaxStackPorts keep stack-net.conf, and the QEMU
// option it becomes, small.
const (
	MaxStackLinks = 8
	MaxStackPorts = 32
)

// ValidateStackLinks checks the stack networks a VM is put on. Each
// network name becomes a QEMU dnssearch= option in stack-net.conf, read by
// start.sh into QEMU's -netdev argument, so it must stay free of "," (QEMU's
// option separator) and of anything a shell or QEMU would read.
func ValidateStackLinks(links []docker.StackLink) error {
	if len(links) > MaxStackLinks {
		return fmt.Errorf("a VM can be on at most %d stack networks", MaxStackLinks)
	}
	seen := map[string]bool{}
	for _, l := range links {
		if err := ValidateStackName(l.Stack); err != nil {
			return err
		}
		if !nameRE.MatchString(l.Network) {
			return fmt.Errorf("network name %q must match %s", l.Network, nameRE.String())
		}
		if seen[l.Network] {
			return fmt.Errorf("network %s is listed twice", l.Network)
		}
		seen[l.Network] = true
	}
	return nil
}

// reservedGuestPorts are already forwarded (22, 3389) or taken inside the
// VM container by the VNC server and noVNC (5900, 8006).
var reservedGuestPorts = map[int]bool{22: true, 3389: true, 5900: true, 8006: true}

// ValidateStackPorts checks the guest ports a stack may reach. Each becomes
// a QEMU hostfwd= option in stack-net.conf (see ValidateStackLinks).
func ValidateStackPorts(ports []int) error {
	if len(ports) > MaxStackPorts {
		return fmt.Errorf("at most %d ports can be open to stacks", MaxStackPorts)
	}
	seen := map[int]bool{}
	for _, p := range ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("port %d is not between 1 and 65535", p)
		}
		if reservedGuestPorts[p] {
			return fmt.Errorf("port %d is already used by the VM (22 and 3389 are always open to stacks)", p)
		}
		if seen[p] {
			return fmt.Errorf("port %d is listed twice", p)
		}
		seen[p] = true
	}
	return nil
}

// StackNetConf is the extra text start.sh appends to the guest's SLIRP
// -netdev option: a forward per stack port, and each stack network as a DNS
// search domain, so a guest that uses DHCP search domains reaches "db"
// as well as "db.<network>". Empty when the VM is on no stack.
func StackNetConf(links []docker.StackLink, ports []int) string {
	var b strings.Builder
	sorted := slices.Clone(ports)
	slices.Sort(sorted)
	for _, p := range sorted {
		fmt.Fprintf(&b, ",hostfwd=tcp:0.0.0.0:%d-:%d", p, p)
	}
	for _, l := range links {
		b.WriteString(",dnssearch=" + l.Network)
	}
	return b.String()
}

// stackNetConfFile, in the VM's /data, is read by start.sh at every start;
// changing it needs a VM restart, not a new container.
const stackNetConfFile = "stack-net.conf"

func writeStackNetConf(vmFS fileOps, req CreateRequest) error {
	if err := vmFS.WriteFile(req.Name+"/"+stackNetConfFile, []byte(StackNetConf(req.StackLinks, req.StackPorts)+"\n"), 0o644); err != nil {
		return fmt.Errorf("writing %s of %s: %w", stackNetConfFile, req.Name, err)
	}
	return nil
}

// SaveStackLinks writes a VM's stack networks and ports into its vm.json
// and stack-net.conf; the container's networks are synced by the caller
// (docker.SyncStackNetworks).
func SaveStackLinks(ctx context.Context, cli *client.Client, node Node, name string, links []docker.StackLink, ports []int) error {
	req, err := LoadMeta(ctx, cli, node, name)
	if err != nil {
		return fmt.Errorf("no saved config for %s: %w", name, err)
	}
	req.Name = name
	req.StackLinks, req.StackPorts = links, ports
	if err := ValidateCreateRequest(req); err != nil {
		return err
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling vm.json: %w", err)
	}
	if err := newFileOps(ctx, cli, node, node.DisksRoot).WriteFile(name+"/vm.json", data, 0o644); err != nil {
		return fmt.Errorf("writing vm.json of %s: %w", name, err)
	}
	return writeStackNetConf(newFileOps(ctx, cli, node, node.VMsDir), req)
}
