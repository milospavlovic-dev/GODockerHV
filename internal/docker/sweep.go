package docker

import (
	"context"
	"log"
	"time"

	"github.com/docker/docker/api/types"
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
		if !helperLeftOver(ctx, cli, c) {
			continue
		}
		if err := cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true}); err != nil {
			log.Printf("removing leftover helper %.12s: %v", c.ID, err)
		}
	}
}

// helperLeftOver says whether nobody waits for a throwaway helper any more.
// One that ran for hours has only just finished: its end counts, not when it
// was made.
func helperLeftOver(ctx context.Context, cli *client.Client, c types.Container) bool {
	since := time.Unix(c.Created, 0)
	if !staleHelper(c.State, since, time.Now()) {
		return false
	}
	insp, err := cli.ContainerInspect(ctx, c.ID)
	if err != nil || insp.State == nil {
		return false
	}
	if end, err := time.Parse(time.RFC3339Nano, insp.State.FinishedAt); err == nil && end.After(since) {
		since = end
	}
	return staleHelper(insp.State.Status, since, time.Now())
}

func staleHelper(state string, since, now time.Time) bool {
	switch state {
	case "created", "exited", "dead":
		return now.Sub(since) > staleHelperAge
	}
	return false
}
