package docker

import (
	"context"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// runQemuImg runs `qemu-img <args...>` inside a throwaway container of the
// managed image, with diskDir bind-mounted at /data — the same "no new host
// dependency" approach the bash app's snapshot feature used (qemu-utils
// already ships in templates/Dockerfile), ported to the Docker SDK instead
// of shelling out to `docker run`. vm is set for a change to its disk, see
// runJobHelper.
func runQemuImg(ctx context.Context, cli *client.Client, vm, diskDir string, args ...string) (string, error) {
	return runJobHelper(ctx, cli, vm, &container.HostConfig{Binds: []string{diskDir + ":/data"}}, append([]string{"qemu-img"}, args...))
}

// diskFile is the boot disk's path inside the /data mount, matching
// generate_vm()'s naming: <VMName>.qcow2 regardless of OS.
func diskFile(name string) string {
	return "/data/" + name + ".qcow2"
}

// ListSnapshots returns the boot disk's internal qcow2 snapshot names.
func ListSnapshots(ctx context.Context, cli *client.Client, name, diskDir string) ([]string, error) {
	out, err := runQemuImg(ctx, cli, "", diskDir, "snapshot", "-l", diskFile(name))
	if err != nil {
		return nil, err
	}
	return parseSnapshotList(out), nil
}

func parseSnapshotList(out string) []string {
	lines := strings.Split(out, "\n")
	snaps := []string{}
	// First two lines are the "Snapshot list:" header and column header.
	for i, line := range lines {
		if i < 2 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		snaps = append(snaps, fields[1])
	}
	return snaps
}

func CreateSnapshot(ctx context.Context, cli *client.Client, name, diskDir, snapName string) error {
	_, err := runQemuImg(ctx, cli, name, diskDir, "snapshot", "-c", snapName, diskFile(name))
	return err
}

func RestoreSnapshot(ctx context.Context, cli *client.Client, name, diskDir, snapName string) error {
	_, err := runQemuImg(ctx, cli, name, diskDir, "snapshot", "-a", snapName, diskFile(name))
	return err
}

func DeleteSnapshot(ctx context.Context, cli *client.Client, name, diskDir, snapName string) error {
	_, err := runQemuImg(ctx, cli, name, diskDir, "snapshot", "-d", snapName, diskFile(name))
	return err
}
