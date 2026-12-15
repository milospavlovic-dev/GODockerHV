package docker

import (
	"context"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// StartVM starts an existing (stopped) VM container by name. It first
// drops networks that were removed since the VM ran (a stack taken down),
// which would otherwise stop the container from starting.
func StartVM(ctx context.Context, cli *client.Client, name string) error {
	if err := repairStaleNetworks(ctx, cli, name); err != nil {
		return err
	}
	return cli.ContainerStart(ctx, name, container.StartOptions{})
}

// LabelACPIStop marks a container whose start.sh turns SIGTERM into an ACPI
// power-button press and SIGUSR1 into an immediate QEMU quit (render's
// acpi-stop template). Containers created before it run QEMU as PID 1, which
// quits on SIGTERM and has no use for SIGUSR1.
const LabelACPIStop = "godockerhv.acpistop"

// LabelTemplate holds render.TemplateHash of the start.sh template a VM's
// container was created with.
const LabelTemplate = "godockerhv.template"

// StopTimeoutSeconds is how long Docker waits for a VM container to exit
// before SIGKILL. Above start.sh's GUEST_SHUTDOWN_WAIT. On a host shutdown
// dockerd waits for the longest stop timeout + 5 s, so docker.service's own
// stop timeout must be above that: install.sh's drop-in sets 200 s
// (systemd's default 90 s would SIGKILL every VM).
const StopTimeoutSeconds = 180

// StopVM shuts a VM down through its guest OS, waiting up to
// StopTimeoutSeconds.
func StopVM(ctx context.Context, cli *client.Client, name string) error {
	timeout := StopTimeoutSeconds
	return cli.ContainerStop(ctx, name, container.StopOptions{Timeout: &timeout})
}

// ForceStopVM quits QEMU right away, without asking the guest.
func ForceStopVM(ctx context.Context, cli *client.Client, name string) error {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return err
	}
	if info.Config.Labels[LabelACPIStop] == "" {
		return cli.ContainerStop(ctx, name, container.StopOptions{})
	}
	timeout := 10
	return cli.ContainerStop(ctx, name, container.StopOptions{Signal: "SIGUSR1", Timeout: &timeout})
}

// SetAutostart toggles the container's restart policy between
// "unless-stopped" and "no" — identical mechanism to the bash dashboard's
// `docker update --restart=...`, no separate systemd/cron service involved.
func SetAutostart(ctx context.Context, cli *client.Client, name string, enabled bool) error {
	policy := container.RestartPolicy{Name: container.RestartPolicyDisabled}
	if enabled {
		policy = container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}
	}
	_, err := cli.ContainerUpdate(ctx, name, container.UpdateConfig{RestartPolicy: policy})
	return err
}

// DiskDir returns the host directory bind-mounted as this VM's OS-data
// mount (/win_data or /lin_data) — the same directory the old
// bash app tracked via Komande.txt's `-v HOSTDIR:/xxx_data` mapping, read
// here directly from live container state instead.
func DiskDir(ctx context.Context, cli *client.Client, name string) (string, error) {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return "", err
	}
	for _, m := range info.Mounts {
		if strings.HasSuffix(m.Destination, "/win_data") ||
			strings.HasSuffix(m.Destination, "/lin_data") {
			return m.Source, nil
		}
	}
	return "", nil
}

// RemoveVM force-removes a VM's container. Deleting its disk directory (and
// the vms/<name> bookkeeping folder) is the caller's responsibility, same
// two-step "remove container, then optionally wipe files" shape as the bash
// dashboard's delete_vm().
func RemoveVM(ctx context.Context, cli *client.Client, name string) error {
	if err := cli.ContainerRemove(ctx, name, container.RemoveOptions{Force: true}); err != nil {
		return err
	}
	forgetStats(name)
	return nil
}
