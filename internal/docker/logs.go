package docker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// VMLog returns the last tail lines of a VM container's output (start.sh
// and QEMU), stdout and stderr interleaved as written, each line prefixed
// with its local time. The log survives stop/start but not a recreate
// (Modify → Save), which makes a new container.
func VMLog(ctx context.Context, cli *client.Client, name string, tail int) (string, error) {
	return ContainerLog(ctx, cli, name, tail, false)
}

// ContainerLog is VMLog for any container; tty says whether it was
// created with a TTY, whose log stream is raw instead of multiplexed.
func ContainerLog(ctx context.Context, cli *client.Client, name string, tail int, tty bool) (string, error) {
	rc, err := cli.ContainerLogs(ctx, name, container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Timestamps: true,
		Tail:       strconv.Itoa(tail),
	})
	if err != nil {
		return "", fmt.Errorf("reading log of %s: %w", name, err)
	}
	defer rc.Close()
	// One buffer for both streams keeps the lines in the order they were
	// written.
	var buf bytes.Buffer
	if tty {
		_, err = io.Copy(&buf, rc)
	} else {
		_, err = stdcopy.StdCopy(&buf, &buf, rc)
	}
	if err != nil && err != io.EOF {
		return "", fmt.Errorf("reading log of %s: %w", name, err)
	}
	return localTimes(buf.String(), time.Local), nil
}

// localTimes turns Docker's "2026-12-04T21:15:01.847967553Z line" prefix
// into "2026-12-04 22:15:01 line" in loc. Lines without a parseable
// timestamp are kept as they are.
func localTimes(s string, loc *time.Location) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		stamp, rest, ok := strings.Cut(l, " ")
		if !ok {
			stamp, rest = l, ""
		}
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			continue
		}
		lines[i] = t.In(loc).Format("2006-01-02 15:04:05") + " " + rest
	}
	if len(lines) == 1 && lines[0] == "" {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}
