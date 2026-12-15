package docker

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// runQemuImg runs `qemu-img <args...>` inside a throwaway container of the
// managed image, with diskDir bind-mounted at /data — the same "no new host
// dependency" approach the bash app's snapshot feature used (qemu-utils
// already ships in templates/Dockerfile), ported to the Docker SDK instead
// of shelling out to `docker run`.
func runQemuImg(ctx context.Context, cli *client.Client, diskDir string, args ...string) (string, error) {
	resp, err := cli.ContainerCreate(ctx,
		&container.Config{
			Image:  ManagedImage,
			Cmd:    append([]string{"qemu-img"}, args...),
			Labels: map[string]string{throwawayLabel: "1"},
		},
		&container.HostConfig{
			Binds: []string{diskDir + ":/data"},
		},
		nil, nil, "",
	)
	if err != nil {
		return "", fmt.Errorf("creating helper container: %w", err)
	}
	defer removeHelper(ctx, cli, resp.ID)

	if err := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("starting helper container: %w", err)
	}

	statusCh, errCh := cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	var exitCode int64
	select {
	case err := <-errCh:
		if err != nil {
			return "", fmt.Errorf("waiting for helper container: %w", err)
		}
	case status := <-statusCh:
		exitCode = status.StatusCode
	}

	logs, err := cli.ContainerLogs(ctx, resp.ID, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return "", fmt.Errorf("reading helper container logs: %w", err)
	}
	defer logs.Close()

	var stdout, stderr bytes.Buffer
	stdcopy.StdCopy(&stdout, &stderr, logs)

	if exitCode != 0 {
		return "", fmt.Errorf("qemu-img %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()+stdout.String()))
	}
	return stdout.String(), nil
}

// diskFile is the boot disk's path inside the /data mount, matching
// generate_vm()'s naming: <VMName>.qcow2 regardless of OS.
func diskFile(name string) string {
	return "/data/" + name + ".qcow2"
}

// ListSnapshots returns the boot disk's internal qcow2 snapshot names.
func ListSnapshots(ctx context.Context, cli *client.Client, name, diskDir string) ([]string, error) {
	out, err := runQemuImg(ctx, cli, diskDir, "snapshot", "-l", diskFile(name))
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
	_, err := runQemuImg(ctx, cli, diskDir, "snapshot", "-c", snapName, diskFile(name))
	return err
}

func RestoreSnapshot(ctx context.Context, cli *client.Client, name, diskDir, snapName string) error {
	_, err := runQemuImg(ctx, cli, diskDir, "snapshot", "-a", snapName, diskFile(name))
	return err
}

func DeleteSnapshot(ctx context.Context, cli *client.Client, name, diskDir, snapName string) error {
	_, err := runQemuImg(ctx, cli, diskDir, "snapshot", "-d", snapName, diskFile(name))
	return err
}
