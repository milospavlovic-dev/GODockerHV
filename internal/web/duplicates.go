package web

import (
	"context"
	"fmt"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// refuseDuplicate refuses to start a VM while one with its identity (Local
// IP, or MAC on the local network) runs on any host this app knows: a
// restored copy or a VM moved to another host must not run next to its
// original. Identities are never changed to make room; only hosts that
// answer are checked.
func (s *Server) refuseDuplicate(ctx context.Context, node vm.Node, cli *client.Client, name string) error {
	ids, err := docker.VMIdentities(ctx, cli)
	if err != nil {
		return err
	}
	target, ok := docker.FindIdentity(ids, name, "")
	if !ok {
		return nil
	}
	if target.OnLAN && target.LANMAC == "" {
		if req, err := vm.LoadMeta(ctx, cli, node, name); err == nil {
			target, _ = docker.FindIdentity(ids, name, req.NetworkMAC)
		}
	}
	for _, n := range vm.LoadNodes(s.configPath, s.vmsDir) {
		others := ids
		if n.Name != node.Name {
			ncli, err := s.clients.Get(n.Name, n.SSHHost, n.Password)
			if err != nil {
				continue
			}
			nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			others, err = docker.VMIdentities(nctx, ncli)
			cancel()
			if err != nil {
				continue
			}
		}
		for _, other := range others {
			if n.Name == node.Name && other.Name == name {
				continue
			}
			if why := docker.Clash(target, other); why != "" {
				return fmt.Errorf("%s with %s is running on %s. Shut it down first", other.Name, why, n.Name)
			}
		}
	}
	return nil
}
