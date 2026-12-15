package docker

import (
	"context"
	"log"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
)

// throwawayLabel marks every short-lived helper container (file
// operations, qemu-img, backup and restore steps).
const throwawayLabel = "godockerhv.throwaway"

// staleHelperAge is far longer than a helper ever sits stopped before its
// own caller reads the output and removes it.
const staleHelperAge = 10 * time.Minute

// SweepHelpers removes throwaway helpers that never got removed: when the
// connection to a remote host breaks mid-operation, the caller's own
// remove has no way to reach the host. Running helpers are never touched
// (a backup step may run for a long time).
func SweepHelpers(ctx context.Context, cli *client.Client) {
	list, err := cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", throwawayLabel)),
	})
	if err != nil {
		log.Printf("listing leftover helpers: %v", err)
		return
	}
	for _, c := range list {
		if !staleHelper(c.State, time.Unix(c.Created, 0), time.Now()) {
			continue
		}
		if err := cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true}); err != nil {
			log.Printf("removing leftover helper %.12s: %v", c.ID, err)
		}
	}
}

func staleHelper(state string, created, now time.Time) bool {
	switch state {
	case "created", "exited", "dead":
		return now.Sub(created) > staleHelperAge
	}
	return false
}
