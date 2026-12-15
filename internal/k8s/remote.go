package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// remoteListScript prints every cluster file of the GODockerHV installed on
// a host, each followed by a line holding one RS byte.
var remoteListScript = vm.InInstall(`for f in "$d"/clusters/*.json; do [ -f "$f" ] && cat "$f" && printf '\n\036\n'; done`) + "; true"

// ListRemote returns the clusters the GODockerHV installed on a remote host
// made. Their files hold the same secrets as ours; the SSH user that
// reads them owns them anyway.
func ListRemote(ctx context.Context, sshHost, password string) ([]*Cluster, error) {
	out, err := docker.RunSSHCommand(ctx, sshHost, password, remoteListScript)
	if err != nil {
		return nil, err
	}
	return parseRemote(out), nil
}

func parseRemote(out string) []*Cluster {
	var list []*Cluster
	for _, part := range strings.Split(out, "\n\x1e\n") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		var c Cluster
		if json.Unmarshal([]byte(part), &c) != nil || c.check() != nil {
			continue
		}
		list = append(list, &c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// check is for a cluster file another app wrote: its VM names reach Docker
// calls and the dashboard, and every action needs exactly one server.
func (c *Cluster) check() error {
	if err := vm.ValidateClusterName(c.Name); err != nil {
		return err
	}
	servers := 0
	for _, n := range c.Nodes {
		if err := vm.ValidateName(n.VM); err != nil {
			return err
		}
		switch n.Role {
		case RoleServer:
			servers++
		case RoleAgent:
		default:
			return fmt.Errorf("node %s: unknown role %q", n.VM, n.Role)
		}
	}
	if servers != 1 {
		return errors.New("a cluster needs exactly one server node")
	}
	return nil
}
