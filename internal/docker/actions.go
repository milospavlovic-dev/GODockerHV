package docker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types"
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

// A VM's container is replaced in steps, each of which leaves no doubt what
// to do if the app or the connection dies after it: one called newSuffix is
// unfinished and goes; one called readySuffix is complete, with the VM's
// files already written for it, and takes the VM's name. The lists skip
// both: they have the same disks as the VM.
const (
	newSuffix   = ".godockerhv-new"
	readySuffix = ".godockerhv-ready"
)

// NewContainerName is what the container that is to replace name's is
// called while it is being made.
func NewContainerName(name string) string { return name + newSuffix }

func isNew(c types.Container) bool {
	n := containerName(c)
	return strings.HasSuffix(n, newSuffix) || strings.HasSuffix(n, readySuffix)
}

// RemoveNew removes the containers that were to replace name's, if any.
func RemoveNew(ctx context.Context, cli *client.Client, name string) error {
	for _, n := range []string{name + newSuffix, name + readySuffix} {
		err := cli.ContainerRemove(ctx, n, container.RemoveOptions{Force: true})
		if err != nil && !client.IsErrNotFound(err) {
			return fmt.Errorf("removing the unused new container of %s: %w", name, err)
		}
	}
	return nil
}

// ErrNotSwapped means that the VM still has its old container.
var ErrNotSwapped = errors.New("its old container stays")

// SwapVM puts the complete new container of name in place of the old one.
// After any error but ErrNotSwapped the swap is finished later (settleNew).
func SwapVM(ctx context.Context, cli *client.Client, name string) error {
	if err := cli.ContainerRename(ctx, name+newSuffix, name+readySuffix); err != nil {
		return fmt.Errorf("naming the new container of %s: %w (%w)", name, err, ErrNotSwapped)
	}
	return finishSwap(ctx, cli, name)
}

func finishSwap(ctx context.Context, cli *client.Client, name string) error {
	var err error
	for try := range 3 {
		if try > 0 {
			time.Sleep(time.Second)
		}
		// Not forced: someone may have started the VM meanwhile, and that
		// would pull its plug.
		err = cli.ContainerRemove(ctx, name, container.RemoveOptions{})
		if err == nil || client.IsErrNotFound(err) {
			if err = cli.ContainerRename(ctx, name+readySuffix, name); err == nil {
				return nil
			}
			continue
		}
		insp, ierr := cli.ContainerInspect(ctx, name)
		if ierr == nil && insp.State != nil && (insp.State.Running || insp.State.Paused) {
			return fmt.Errorf("%s was started meanwhile (%w)", name, ErrNotSwapped)
		}
	}
	return fmt.Errorf("putting the new container of %s in place (it is tried again): %w", name, err)
}

// settleAfter is far longer than a swap takes: one that is under way in
// another app must not be touched even when its lock can't be judged.
const settleAfter = 2 * time.Minute

var settling sync.Map // container IDs being settled

// settleNew ends a replacement that an app or a connection died in.
func settleNew(cli *client.Client, c types.Container) {
	if time.Since(time.Unix(c.Created, 0)) < settleAfter {
		return
	}
	if _, busy := settling.LoadOrStore(c.ID, true); busy {
		return
	}
	go func() {
		// Kept for a while after a failure too: ListVMs asks every few
		// seconds.
		defer time.AfterFunc(settleAfter, func() { settling.Delete(c.ID) })
		ctx, cancel := context.WithTimeout(context.Background(), settleAfter)
		defer cancel()
		if err := settleOne(ctx, cli, containerName(c)); err != nil {
			log.Printf("finishing a change: %v", err)
		}
	}()
}

func settleOne(ctx context.Context, cli *client.Client, unnamed string) error {
	name, ready := strings.CutSuffix(unnamed, readySuffix)
	name = strings.TrimSuffix(name, newSuffix)
	unlock, err := LockVM(ctx, cli, name, "change", "app")
	if err != nil {
		return err
	}
	defer unlock()
	if ready {
		return finishSwap(ctx, cli, name)
	}
	if err := cli.ContainerRemove(ctx, unnamed, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
		return fmt.Errorf("removing the unfinished new container of %s: %w", name, err)
	}
	return nil
}

// RemoveVM force-removes a VM's container. Deleting its disk directory (and
// the vms/<name> bookkeeping folder) is the caller's responsibility, same
// two-step "remove container, then optionally wipe files" shape as the bash
// dashboard's delete_vm().
func RemoveVM(ctx context.Context, cli *client.Client, name string) error {
	// First: left alone, it would come back as the VM.
	if err := RemoveNew(ctx, cli, name); err != nil {
		return err
	}
	if err := cli.ContainerRemove(ctx, name, container.RemoveOptions{Force: true}); err != nil {
		return err
	}
	return nil
}
