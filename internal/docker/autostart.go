package docker

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
)

// AutostartContainerName runs `dockerhv autostart` (internal/autostart):
// it starts the VMs that have an autostart order, in that order, after a
// host or Docker restart.
const AutostartContainerName = "godockerhv-autostart"

// AutostartHostRoot is where the host's / is mounted (read-only) in the
// autostart container, to read each VM's vm.json from its disk folder,
// wherever that is.
const AutostartHostRoot = "/host"

var autostartSpec = helperSpec{
	name:         AutostartContainerName,
	versionLabel: "godockerhv.autostart.version",
	binaryLabel:  "godockerhv.autostart.binary",
	cmd:          "autostart",
	volume:       "godockerhv-autostart",
	// The volume remembers which VMs were running; one left over from an
	// earlier helper would start VMs stopped long ago.
	freshVolume: true,
}

func ensureAutostart(ctx context.Context, cli *client.Client, exe, build string) error {
	return ensureHelper(ctx, cli, autostartSpec, exe, build, func(hc *container.HostConfig) {
		hc.NetworkMode = "none"
		// See ensureBackupHelper: it checks the locks of this host's app.
		hc.PidMode = "host"
		hc.Mounts = append(hc.Mounts, mount.Mount{
			Type: mount.TypeBind, Source: "/", Target: AutostartHostRoot, ReadOnly: true,
			BindOptions: &mount.BindOptions{Propagation: mount.PropagationRSlave},
		})
	})
}

// EnsureAutostart makes sure AutostartContainerName runs this app's binary.
func EnsureAutostart(ctx context.Context, cli *client.Client, exe, version string) error {
	build, err := localBuild(exe, version)
	if err != nil {
		return err
	}
	return ensureAutostart(ctx, cli, exe, build)
}

// EnsureRemoteAutostart is EnsureAutostart for a host reached over SSH,
// running the binary of the GODockerHV installed there (see
// EnsureRemoteNetd; exe comes from vm.DiscoverBinary).
func EnsureRemoteAutostart(ctx context.Context, cli *client.Client, sshHost, password, exe string) error {
	build, err := readRemoteBuild(ctx, sshHost, password, exe)
	if err != nil {
		return err
	}
	return ensureAutostart(ctx, cli, exe, build)
}

// RefreshAutostart replaces an existing autostart container that runs
// another build; it never creates one.
func RefreshAutostart(ctx context.Context, cli *client.Client, exe, version string) error {
	if _, exists, err := inspectHelper(ctx, cli, AutostartContainerName); !exists {
		return err
	}
	return EnsureAutostart(ctx, cli, exe, version)
}

// RemoveAutostart removes the autostart container and its state, once no
// VM on the host has an order.
func RemoveAutostart(ctx context.Context, cli *client.Client) error {
	err := cli.ContainerRemove(ctx, AutostartContainerName, container.RemoveOptions{Force: true})
	if err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing %s: %w", AutostartContainerName, err)
	}
	if err := cli.VolumeRemove(ctx, autostartSpec.volume, true); err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing volume %s: %w", autostartSpec.volume, err)
	}
	return nil
}
