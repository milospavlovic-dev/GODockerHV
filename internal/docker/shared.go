package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// SharedAddress is an extra address in a host network that moves between
// "Local IP" VMs by itself: a cluster's own address, an availability group
// listener, a keepalived virtual IP. The host routes it to the routed
// bridge while at least one of VMs runs; which of them holds it is the
// guests' business (whoever answers ARP on the bridge gets the traffic).
type SharedAddress struct {
	IP   string   `json:"ip"`
	Name string   `json:"name,omitempty"`
	VMs  []string `json:"vms"`
}

// SharedAddressesFile is netd's list, in its state volume: netd must have
// it after a reboot without this app, and only netd writes it.
const SharedAddressesFile = "/state/shared-addresses.json"

// Subcommands of `dockerhv netd`, run inside its container.
const (
	NetdSetShared    = "set-shared"
	NetdRemoveShared = "remove-shared"
)

// SharedAddresses reads the list from the host's netd container, running
// or not; a host without one has no shared addresses.
func SharedAddresses(ctx context.Context, cli *client.Client) ([]SharedAddress, error) {
	rc, _, err := cli.CopyFromContainer(ctx, NetdContainerName, SharedAddressesFile)
	if client.IsErrNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the shared addresses: %w", err)
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	if _, err := tr.Next(); err != nil {
		return nil, fmt.Errorf("reading the shared addresses: %w", err)
	}
	data, err := io.ReadAll(tr)
	if err != nil {
		return nil, fmt.Errorf("reading the shared addresses: %w", err)
	}
	var list []SharedAddress
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("reading the shared addresses: %w", err)
	}
	return list, nil
}

// SetSharedAddress adds a, or replaces the one with the same IP, and
// applies it at once. netd must already run this app's build (EnsureNetd).
func SetSharedAddress(ctx context.Context, cli *client.Client, a SharedAddress) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return netdExec(ctx, cli, NetdSetShared, string(b))
}

func RemoveSharedAddress(ctx context.Context, cli *client.Client, ip string) error {
	return netdExec(ctx, cli, NetdRemoveShared, ip)
}

func netdExec(ctx context.Context, cli *client.Client, args ...string) error {
	ex, err := cli.ContainerExecCreate(ctx, NetdContainerName, container.ExecOptions{
		Cmd:          append([]string{netdBinary, "netd"}, args...),
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return fmt.Errorf("running %s in %s: %w", args[0], NetdContainerName, err)
	}
	att, err := cli.ContainerExecAttach(ctx, ex.ID, container.ExecAttachOptions{})
	if err != nil {
		return fmt.Errorf("running %s in %s: %w", args[0], NetdContainerName, err)
	}
	defer att.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, att.Reader); err != nil {
		return fmt.Errorf("running %s in %s: %w", args[0], NetdContainerName, err)
	}
	insp, err := cli.ContainerExecInspect(ctx, ex.ID)
	if err != nil {
		return fmt.Errorf("running %s in %s: %w", args[0], NetdContainerName, err)
	}
	if insp.ExitCode != 0 {
		return fmt.Errorf("%s failed on the host: %s", args[0], strings.TrimSpace(out.String()))
	}
	return nil
}
