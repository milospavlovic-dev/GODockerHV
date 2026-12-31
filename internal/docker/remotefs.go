package docker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// remoteHelperMount is the in-container path every remote file-op helper
// below bind-mounts rootDir at — matches the /data convention start.sh's
// own bind mount already uses.
const remoteHelperMount = "/data"

// These functions exist because Docker bind-mounts are resolved by the
// daemon's own filesystem, not the API client's — a node reached over SSH
// (see ClientManager) gives this app no other way to create/read/write a
// file on that machine. Same throwaway-container pattern as runQemuImg in
// snapshots.go, generalized to arbitrary commands; rootDir must already
// exist (it's always one of a node's configured disks_root/iso_repo/
// vms_dir) so no function here ever needs to bind-mount a path that
// might not exist yet — only relPath, created/read inside the container,
// needs to be new.

// runHelperArgv runs cmd (a plain argv — no shell involved unless cmd[0]
// is itself "sh") inside a throwaway container of the managed image with
// rootDir bind-mounted at remoteHelperMount, and returns its stdout.
func runHelperArgv(ctx context.Context, cli *client.Client, rootDir string, cmd []string) (string, error) {
	return runHelper(ctx, cli, &container.HostConfig{Binds: []string{rootDir + ":" + remoteHelperMount}}, cmd)
}

// runHelper runs cmd in a throwaway container of the managed image with
// the given mounts and returns its stdout; a non-zero exit is an error
// carrying its output.
func runHelper(ctx context.Context, cli *client.Client, hc *container.HostConfig, cmd []string) (string, error) {
	return runJobHelper(ctx, cli, "", hc, cmd)
}

// runJobHelper is runHelper for a step of vm's backup or restore: the
// label keeps vm's lock alive while it runs (see lockAlive).
func runJobHelper(ctx context.Context, cli *client.Client, vm string, hc *container.HostConfig, cmd []string) (string, error) {
	labels := map[string]string{throwawayLabel: "1"}
	if vm != "" {
		labels[jobVMLabel] = vm
	}
	resp, err := cli.ContainerCreate(ctx,
		&container.Config{Image: ManagedImage, Cmd: cmd, Labels: labels},
		hc,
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
		out := strings.TrimSpace(stderr.String() + stdout.String())
		if len(cmd) > 2 && cmd[1] == "-c" {
			// A script's text says nothing to the user; its own message does.
			return "", errors.New(out)
		}
		return "", fmt.Errorf("%s: %s", strings.Join(cmd, " "), out)
	}
	return stdout.String(), nil
}

// removeHelper removes a throwaway container even when ctx was cancelled
// (the browser gave up on the request): with ctx itself the remove fails
// and the stopped container is left behind for good.
func removeHelper(ctx context.Context, cli *client.Client, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true})
}

// RemoteMkdirAll creates relPath (and any missing parents) inside rootDir
// on the node cli is connected to, then chmods the leaf directory to mode
// — e.g. 0700 for a VM's own bookkeeping/disk directory, matching the
// local node's os.MkdirAll(..., 0o700) rationale: keeps other local users
// on that node out of a directory that ends up holding a QMP socket.
func RemoteMkdirAll(ctx context.Context, cli *client.Client, rootDir, relPath string, mode uint32) error {
	target := remoteHelperMount + "/" + relPath
	modeStr := strconv.FormatUint(uint64(mode), 8)
	_, err := runHelperArgv(ctx, cli, rootDir,
		[]string{"sh", "-c", `mkdir -p "$1" && chmod "$2" "$1" && ` + chownToRootOwner, "sh", target, modeStr})
	return err
}

// chownToRootOwner (a script tail; $1 is the target) gives the target and
// its folders up to the mount the owner of the mount itself, the node's
// user: the helper runs as root, and that user reads vm.json over SSH for
// the dashboard (ApplyRemoteDetails), which a root-owned 0700 folder
// stops.
const chownToRootOwner = `o=$(stat -c %u:%g ` + remoteHelperMount + `) && d="$1" && while [ "$d" != ` + remoteHelperMount + ` ] && [ "$d" != / ]; do chown "$o" "$d" || exit 1; d=$(dirname "$d"); done`

// RemoteWriteFile writes content to relPath inside rootDir on the node cli
// is connected to, with mode; a write that fails leaves the old file. Content travels as a
// base64-encoded argv element (passed as a positional shell parameter,
// never interpolated into the script text — same injection-safety
// reasoning as everywhere else in this app) rather than over container
// stdin — simpler and safer than plumbing ContainerAttach, and comfortably
// sufficient for what this app writes remotely (start.sh, vm.json,
// vnc.pwd — a few KB at most, well under any argv/env size limit). A
// large file transfer would need stdin instead; not a need here.
func RemoteWriteFile(ctx context.Context, cli *client.Client, rootDir, relPath string, content []byte, mode uint32) error {
	encoded := base64.StdEncoding.EncodeToString(content)
	target := remoteHelperMount + "/" + relPath
	modeStr := strconv.FormatUint(uint64(mode), 8)
	_, err := runHelperArgv(ctx, cli, rootDir,
		[]string{"sh", "-c", `t="$2.godockerhv-new"; echo "$1" | base64 -d > "$t" && chmod "$3" "$t" && mv "$t" "$2" || { rm -f "$t"; exit 1; }; set -- "$2"; ` + chownToRootOwner, "sh", encoded, target, modeStr})
	return err
}

// RemoteReadFile reads relPath from inside rootDir on the node cli is
// connected to.
func RemoteReadFile(ctx context.Context, cli *client.Client, rootDir, relPath string) ([]byte, error) {
	out, err := runHelperArgv(ctx, cli, rootDir, []string{"cat", remoteHelperMount + "/" + relPath})
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// RemoteFileExists reports whether relPath exists inside rootDir on the
// node cli is connected to — used for the same "generate once, reuse on
// every later recreate" checks vm.Create already does locally (UUID, MAC,
// VNC password).
func RemoteFileExists(ctx context.Context, cli *client.Client, rootDir, relPath string) (bool, error) {
	out, err := runHelperArgv(ctx, cli, rootDir,
		[]string{"sh", "-c", `if [ -e "$1" ]; then echo yes; else echo no; fi`, "sh", remoteHelperMount + "/" + relPath})
	if err != nil {
		return false, fmt.Errorf("checking for %s: %w", relPath, err)
	}
	return parseExists(relPath, out)
}

// parseExists takes only a clear answer: callers write a file or make a VM
// where nothing exists, so a failed check must never read as "not there".
func parseExists(relPath, out string) (bool, error) {
	switch strings.TrimSpace(out) {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	}
	return false, fmt.Errorf("checking for %s: unexpected answer %q", relPath, out)
}

// RemoteRemoveAll removes relPath (a file or a whole directory tree)
// inside rootDir on the node cli is connected to — the remote equivalent
// of os.RemoveAll, used when deleting a VM's bookkeeping/disk directory on
// a non-local node.
func RemoteRemoveAll(ctx context.Context, cli *client.Client, rootDir, relPath string) error {
	_, err := runHelperArgv(ctx, cli, rootDir, []string{"rm", "-rf", remoteHelperMount + "/" + relPath})
	return err
}

// RemoteReadSubdirs lists the immediate subdirectory names inside relPath
// (relative to rootDir, "" for rootDir itself) on the node cli is
// connected to — e.g. scanning a node's disks_root for orphaned per-VM
// folders (a container gone, disk left behind).
func RemoteReadSubdirs(ctx context.Context, cli *client.Client, rootDir, relPath string) ([]string, error) {
	target := remoteHelperMount
	if relPath != "" {
		target += "/" + relPath
	}
	out, err := runHelperArgv(ctx, cli, rootDir, []string{"find", target, "-mindepth", "1", "-maxdepth", "1", "-type", "d", "-printf", "%f\\n"})
	if err != nil {
		return nil, err
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return []string{}, nil
	}
	return strings.Split(out, "\n"), nil
}

// RemoteReadDir lists the non-directory entries directly inside relPath
// (relative to rootDir, "" for rootDir itself) on the node cli is
// connected to — e.g. a node's iso_repo, for the wizard's ISO picker.
// Filenames containing a newline would break this (ls/find output is
// newline-delimited) — an accepted limitation of the throwaway-container
// approach, not expected to matter for real ISO/disk filenames.
func RemoteReadDir(ctx context.Context, cli *client.Client, rootDir, relPath string) ([]string, error) {
	target := remoteHelperMount
	if relPath != "" {
		target += "/" + relPath
	}
	out, err := runHelperArgv(ctx, cli, rootDir, []string{"find", target, "-maxdepth", "1", "-type", "f", "-printf", "%f\\n"})
	if err != nil {
		return nil, err
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return []string{}, nil
	}
	return strings.Split(out, "\n"), nil
}
