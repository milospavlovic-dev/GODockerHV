package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
)

// NetdContainerName runs `dockerhv netd` (internal/netd) on the local host.
const NetdContainerName = "godockerhv-netd"

const (
	netdBinary       = "/usr/local/bin/dockerhv"
	netdVersionLabel = "godockerhv.netd.version"
	netdBinaryLabel  = "godockerhv.netd.binary"
	netdStateVolume  = "godockerhv-netd"
)

// EnsureNetd makes sure NetdContainerName runs this app's binary (exe, at
// version). A container from another version or path is replaced.
//
// Privileged with the host's network namespace: netd writes the host's
// /proc/sys/net and its routes/iptables, which Docker keeps read-only even
// with NET_ADMIN. Restarts with Docker itself, so a "Local IP" VM with
// autostart gets its host side back after a reboot without this app.
func EnsureNetd(ctx context.Context, cli *client.Client, exe, version string) error {
	build, err := localBuild(exe, version)
	if err != nil {
		return err
	}
	return ensureNetd(ctx, cli, exe, build)
}

// localBuild labels a helper container with the binary it runs. A dev
// build keeps its version string across rebuilds; the hash still tells the
// binaries apart.
func localBuild(exe, version string) (string, error) {
	sum, err := fileSHA256(exe)
	if err != nil {
		return "", err
	}
	return version + "+" + sum[:12], nil
}

// EnsureRemoteNetd is EnsureNetd for a host reached over SSH, running the
// binary of the GODockerHV installed there (exe, a path on that host). The
// label is built the same way that host's own service builds it, so the two
// apps agree on the container instead of replacing each other's.
//
// exe is spliced into a shell command: the caller takes it from
// vm.DiscoverBinary, which allow-lists it.
func EnsureRemoteNetd(ctx context.Context, cli *client.Client, sshHost, password, exe string) error {
	build, err := readRemoteBuild(ctx, sshHost, password, exe)
	if err != nil {
		return err
	}
	return ensureNetd(ctx, cli, exe, build)
}

func readRemoteBuild(ctx context.Context, sshHost, password, exe string) (string, error) {
	out, err := RunSSHCommand(ctx, sshHost, password, "'"+exe+"' -version && sha256sum '"+exe+"'")
	if err != nil {
		return "", fmt.Errorf("reading %s on %s: %w", exe, sshHost, err)
	}
	build, err := remoteBuild(out)
	if err != nil {
		return "", fmt.Errorf("reading %s on %s: %w", exe, sshHost, err)
	}
	return build, nil
}

func remoteBuild(out string) (string, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		return "", fmt.Errorf("unexpected output %q", out)
	}
	version := strings.TrimSpace(lines[0])
	sum, _, _ := strings.Cut(lines[1], " ")
	if version == "" || len(sum) != 64 {
		return "", fmt.Errorf("unexpected output %q", out)
	}
	return version + "+" + sum[:12], nil
}

func ensureNetd(ctx context.Context, cli *client.Client, exe, build string) error {
	return ensureHelper(ctx, cli, helperSpec{
		name:         NetdContainerName,
		versionLabel: netdVersionLabel,
		binaryLabel:  netdBinaryLabel,
		cmd:          "netd",
		volume:       netdStateVolume,
	}, exe, build, func(hc *container.HostConfig) {
		hc.NetworkMode = "host"
		hc.Privileged = true
	})
}

// helperSpec describes one of the app's own long-running containers: our
// image running the installed dockerhv binary (mounted read-only) with a
// subcommand, Docker's socket and a state volume, restarting with Docker.
type helperSpec struct {
	name, versionLabel, binaryLabel, cmd, volume string
	args                                         []string // after cmd
	// freshVolume empties the state volume when the container is created
	// from scratch (not when an upgrade replaces it).
	freshVolume bool
}

func helperCmd(spec helperSpec) []string {
	return append([]string{netdBinary, spec.cmd}, spec.args...)
}

func ensureHelper(ctx context.Context, cli *client.Client, spec helperSpec, exe, build string, tune func(*container.HostConfig)) error {
	insp, exists, err := inspectHelper(ctx, cli, spec.name)
	if err != nil {
		return err
	}
	if exists && insp.Config.Labels[spec.versionLabel] == build && insp.Config.Labels[spec.binaryLabel] == exe && insp.State.Running &&
		slices.Equal(insp.Config.Cmd, helperCmd(spec)) {
		return nil
	}
	if !exists && spec.freshVolume {
		if err := cli.VolumeRemove(ctx, spec.volume, true); err != nil && !client.IsErrNotFound(err) {
			return fmt.Errorf("clearing volume %s: %w", spec.volume, err)
		}
	}

	hc := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		Mounts: []mount.Mount{
			{Type: mount.TypeBind, Source: exe, Target: netdBinary, ReadOnly: true},
			{Type: mount.TypeBind, Source: "/var/run/docker.sock", Target: "/var/run/docker.sock"},
			{Type: mount.TypeVolume, Source: spec.volume, Target: "/state"},
		},
	}
	tune(hc)
	// A caller that goes away must not leave the old helper removed and the
	// new one not started.
	ctx = context.WithoutCancel(ctx)
	// The old one goes only once the new one is made: later starts of the
	// app replace a helper, but never make one that is missing.
	newName := spec.name + newHelperSuffix
	if err := cli.ContainerRemove(ctx, newName, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing old %s: %w", newName, err)
	}
	_, err = cli.ContainerCreate(ctx,
		&container.Config{
			Image:  ManagedImage,
			Cmd:    helperCmd(spec),
			Labels: map[string]string{spec.versionLabel: build, spec.binaryLabel: exe},
		},
		hc, nil, nil, newName,
	)
	if err != nil {
		return fmt.Errorf("creating %s: %w", spec.name, err)
	}
	if exists {
		if err := cli.ContainerRemove(ctx, spec.name, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
			return fmt.Errorf("removing old %s: %w", spec.name, err)
		}
	}
	if err := cli.ContainerRename(ctx, newName, spec.name); err != nil {
		return fmt.Errorf("naming the new %s: %w", spec.name, err)
	}
	if err := cli.ContainerStart(ctx, spec.name, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting %s: %w", spec.name, err)
	}
	return nil
}

const newHelperSuffix = "-new"

// inspectHelper finds a helper, also one whose replacement was cut off
// between removing the old container and naming the new one.
func inspectHelper(ctx context.Context, cli *client.Client, name string) (insp types.ContainerJSON, exists bool, err error) {
	insp, err = cli.ContainerInspect(ctx, name)
	if client.IsErrNotFound(err) {
		if err = cli.ContainerRename(ctx, name+newHelperSuffix, name); err == nil {
			insp, err = cli.ContainerInspect(ctx, name)
		}
	}
	if client.IsErrNotFound(err) {
		return insp, false, nil
	}
	return insp, err == nil, err
}

// RefreshNetd replaces an existing netd container that runs another build;
// it never creates one — that happens when the first VM gets "Local IP".
func RefreshNetd(ctx context.Context, cli *client.Client, exe, version string) error {
	if _, exists, err := inspectHelper(ctx, cli, NetdContainerName); !exists {
		return err
	}
	return EnsureNetd(ctx, cli, exe, version)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
