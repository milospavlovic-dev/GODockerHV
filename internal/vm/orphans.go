package vm

import (
	"context"
	"os"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
)

// Orphan is a disksRoot/<name> folder that still has its vm.json but no
// matching Docker container — e.g. one `docker container prune` (Clean)
// removed while the container's disk survived untouched.
type Orphan struct {
	Name   string `json:"name"`
	OSType string `json:"os_type"`
	Node   string `json:"node"`
}

// ListOrphans scans node's DisksRoot (the same folder Create binds each
// VM's disk from) for subfolders with a vm.json whose container no longer
// exists, so the dashboard can offer to recreate them from that saved
// metadata. A single ContainerNames call covers every candidate regardless
// of how many there are, rather than one ContainerInspect round trip each.
func ListOrphans(ctx context.Context, cli *client.Client, node Node) ([]Orphan, error) {
	names, err := newFileOps(ctx, cli, node, node.DisksRoot).ReadSubdirs("")
	if err != nil {
		if node.IsLocal() && os.IsNotExist(err) {
			return []Orphan{}, nil
		}
		return nil, err
	}

	existing, err := docker.ContainerNames(ctx, cli)
	if err != nil {
		return nil, err
	}

	orphans := []Orphan{}
	for _, name := range names {
		if existing[name] {
			continue
		}
		req, err := LoadMeta(ctx, cli, node, name)
		if err != nil {
			continue // no vm.json (predates this feature, or a failed create) — nothing to recover from
		}
		orphans = append(orphans, Orphan{Name: name, OSType: req.OSType, Node: node.Name})
	}
	return orphans, nil
}
