package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"

	"dockerhv/internal/render"
)

// VM is the dashboard's view of one VM container: enough to render the
// table (name, OS, live status, published ports, autostart) without the
// frontend ever needing to know about Docker's own API shapes.
type VM struct {
	Name       string `json:"name"`
	OSType     string `json:"os_type"`
	Status     string `json:"status"`
	VNCPort    uint16 `json:"vnc_port,omitempty"`
	VNCRawPort uint16 `json:"vnc_raw_port,omitempty"`
	RDPPort    uint16 `json:"rdp_port,omitempty"`
	SSHPort    uint16 `json:"ssh_port,omitempty"`
	K8sAPIPort uint16 `json:"-"`
	Autostart  bool   `json:"autostart"`
	// From vm.json: start position after a host or Docker restart (0 =
	// not ordered) and the seconds to wait before the next VM.
	AutostartOrder int    `json:"autostart_order,omitempty"`
	AutostartDelay int    `json:"autostart_delay,omitempty"`
	Network        string `json:"network,omitempty"`
	// From vm.json: the stack networks the VM is on, and the ports a
	// stack reaches in the guest besides 22 and 3389.
	StackLinks []StackLink `json:"stack_links,omitempty"`
	StackPorts []int       `json:"stack_ports,omitempty"`
	LocalIP    string      `json:"local_ip,omitempty"` // from the container's LabelLocalIP: the address it was created with, not vm.json's remembered one
	LocalGW    string      `json:"local_gw,omitempty"`
	Cluster    string      `json:"cluster,omitempty"` // from LabelCluster: the k8s cluster this VM is a node of
	Node       string      `json:"node,omitempty"`    // which configured node this VM is on — set by the caller (ListVMs itself only ever talks to one daemon at a time), not read from vm.json
	CPUPercent float64     `json:"cpu_percent,omitempty"`
	MemUsedMB  uint64      `json:"mem_used_mb,omitempty"`
	MemLimitMB uint64      `json:"mem_limit_mb,omitempty"`
	// The guest's own view, from its balloon driver (set by the caller,
	// local node only); zero when the guest doesn't report.
	GuestMemTotalMB uint64 `json:"guest_mem_total_mb,omitempty"`
	GuestMemUsedMB  uint64 `json:"guest_mem_used_mb,omitempty"`
	Allocation      `json:"allocation"`
	// From vm.json: a cloud VM's static address/prefix on a custom network.
	CloudAddress string `json:"cloud_address,omitempty"`
	// The last scheduled backup, from the host's backup helper (set by the
	// caller).
	LastBackup *BackupRun `json:"last_backup,omitempty"`

	// Whether its container is older than the image or the start.sh
	// template (set by the caller, see Outdated); empty when up to date.
	Outdated []string `json:"outdated,omitempty"`
	// What the container was created from: image ID, template label, and
	// whether it has the ACPI stop label (containers from before it don't).
	ImageID  string `json:"-"`
	Template string `json:"-"`
	ACPIStop bool   `json:"-"`

	// Host paths of the /data and OS-data mounts, as the VM's own Docker
	// daemon sees them.
	appDir, diskDir string
}

// StatsSocket is the host path of the VM's stats-only QMP socket.
func (v VM) StatsSocket() string {
	if v.appDir == "" {
		return ""
	}
	return v.appDir + "/qmp-stats.sock"
}

// ContainerNames returns the set of every container name on the host
// (running or stopped), via a single ContainerList call — cost flat
// regardless of container count, so callers checking existence for many
// names at once (e.g. an orphaned-VM scan) don't pay one ContainerInspect
// round trip per name the way NameTaken does for a single lookup.
func ContainerNames(ctx context.Context, cli *client.Client) (map[string]bool, error) {
	summaries, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(summaries))
	for _, c := range summaries {
		names[containerName(c)] = true
	}
	return names, nil
}

// ListVMs returns every container this app manages, identified structurally
// by an OS-data mount (/win_data or /lin_data — the same
// convention the bash dashboard's OS-sniffing already relies on) rather than
// by image ancestor. This is deliberate: an `ancestor=<tag>` filter breaks
// the moment the image is rebuilt, since Docker then shows a container
// created from the old build under its now-untagged image ID instead of the
// tag (confirmed live: DCK-MONTEREY, created before a same-day image
// rebuild, no longer matches ancestor=debian13-hypervisor even though it's
// still very much one of our VMs). Mount shape survives rebuilds.
//
// One batched ContainerList call covers every container on the host (cost
// flat regardless of VM count), plus one concurrent ContainerInspect per
// matched VM to read its restart policy (the list summary type doesn't
// carry that field).
func ListVMs(ctx context.Context, cli *client.Client) ([]VM, error) {
	summaries, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}

	vms := []VM{}
	var ids []string
	for _, c := range summaries {
		osType, ok := sniffOSType(c.Mounts)
		if !ok {
			continue // not one of ours
		}
		if isNew(c) {
			settleNew(cli, c)
			continue
		}

		vms = append(vms, VM{
			Name:     containerName(c),
			OSType:   osType,
			Status:   c.State,
			LocalIP:  c.Labels[LabelLocalIP],
			Cluster:  c.Labels[LabelCluster],
			LocalGW:  c.Labels[LabelLocalGateway],
			ImageID:  c.ImageID,
			Template: c.Labels[LabelTemplate],
			ACPIStop: c.Labels[LabelACPIStop] != "",
		})
		ids = append(ids, c.ID)
	}

	// Ports and autostart come from ContainerInspect, not the ContainerList
	// summary: the summary's Ports field only reflects currently-bound
	// sockets, so a stopped VM would show no ports at all. HostConfig's
	// PortBindings holds the configured mapping regardless of run state,
	// matching the bash dashboard's behavior of always showing configured
	// ports whether the VM is running or not.
	//
	// Fully populated (and never resized) before any goroutine touches it,
	// so concurrent index-writes below are race-free without a mutex.
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, id string) {
			defer wg.Done()
			info, err := cli.ContainerInspect(ctx, id)
			if err != nil {
				return
			}
			applyInspectDetails(&vms[idx], info, !isRemote(cli))

			// Stats are only meaningful (and only available) for a running
			// container; skip the extra API round-trip for stopped VMs.
			if vms[idx].Status != "running" {
				return
			}
			stats, err := FetchStats(ctx, cli, id)
			if err == nil {
				vms[idx].CPUPercent = stats.CPUPercent
				vms[idx].MemUsedMB = stats.MemUsedMB
				vms[idx].MemLimitMB = stats.MemLimitMB
			}
		}(i, id)
	}
	wg.Wait()

	return vms, nil
}

// GetVM looks up a single VM by container name — used where only one VM's
// live detail is needed (e.g. resolving its RDP port before launching
// FreeRDP), instead of paying for a full ListVMs scan. Any other container
// on the host (our helpers, the user's own) is "not a VM": every handler
// resolves its target through here, and an operator must not be able to
// stop or read the logs of an arbitrary container.
func GetVM(ctx context.Context, cli *client.Client, name string) (VM, error) {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return VM{}, err
	}
	osType, ok := sniffOSType(info.Mounts)
	if !ok {
		return VM{}, fmt.Errorf("%s is not a VM", name)
	}
	vm := VM{Name: strings.TrimPrefix(info.Name, "/"), OSType: osType, ImageID: info.Image}
	if info.State != nil {
		vm.Status = info.State.Status
	}
	if info.Config != nil {
		l := info.Config.Labels
		vm.LocalIP, vm.Cluster, vm.LocalGW = l[LabelLocalIP], l[LabelCluster], l[LabelLocalGateway]
		vm.Template, vm.ACPIStop = l[LabelTemplate], l[LabelACPIStop] != ""
	}
	applyInspectDetails(&vm, info, !isRemote(cli))
	return vm, nil
}

// VMStates maps every VM container's name to its state, from one
// ContainerList: none of ListVMs' per-VM inspect and stats calls.
func VMStates(ctx context.Context, cli *client.Client) (map[string]string, error) {
	summaries, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range summaries {
		if _, ok := sniffOSType(c.Mounts); ok && !isNew(c) {
			out[containerName(c)] = c.State
		}
	}
	return out, nil
}

// applyInspectDetails fills in the fields only ContainerInspect carries
// (restart policy, configured port bindings, and — by reading the VM's own
// mounted start.sh/qcow2 files — its originally-allocated CPU/RAM/disk and
// current disk usage) onto an already-identified VM.
func applyInspectDetails(vm *VM, info types.ContainerJSON, local bool) {
	if info.HostConfig == nil {
		return
	}
	vm.Autostart = info.HostConfig.RestartPolicy.IsAlways() ||
		info.HostConfig.RestartPolicy.IsUnlessStopped()

	for guestPort, bindings := range info.HostConfig.PortBindings {
		if len(bindings) == 0 {
			continue
		}
		hostPort, err := strconv.Atoi(bindings[0].HostPort)
		if err != nil {
			continue
		}
		switch guestPort.Port() {
		case "8006":
			vm.VNCPort = uint16(hostPort)
		case "5900":
			vm.VNCRawPort = uint16(hostPort)
		case "3389":
			vm.RDPPort = uint16(hostPort)
		case "22":
			vm.SSHPort = uint16(hostPort)
		case "6443":
			vm.K8sAPIPort = uint16(hostPort)
		}
	}

	var appDir, diskDir string
	for _, m := range info.Mounts {
		if m.Destination == "/data" {
			appDir = m.Source
		}
		if _, ok := sniffOSType([]types.MountPoint{m}); ok {
			diskDir = m.Source
		}
	}
	vm.appDir, vm.diskDir = appDir, diskDir
	if !local {
		// These paths are the other host's; this one may have a VM of its
		// own there. The caller reads them over SSH (ApplyRemoteDetails).
		return
	}
	if appDir != "" && diskDir != "" {
		if alloc, ok := readAllocation(appDir, diskDir, vm.Name); ok {
			vm.Allocation = alloc
		}
	}
	if diskDir != "" {
		if data, err := os.ReadFile(filepath.Join(diskDir, "vm.json")); err == nil {
			vm.applyMeta(data)
		}
	}
}

// applyMeta reads the few fields the table shows out of a VM's vm.json
// (written by vm.Create) without importing the vm package, which already
// imports this one for container creation and would otherwise cycle.
func (v *VM) applyMeta(data []byte) {
	meta := ParseMeta(data)
	v.Network = meta.Network
	v.StackLinks = meta.StackLinks
	v.StackPorts = meta.StackPorts
	v.CloudAddress = meta.CloudAddress
	v.AutostartOrder = meta.AutostartOrder
	v.AutostartDelay = meta.AutostartDelay
	if meta.AutostartOrder > 0 {
		v.Autostart = true
	}
}

// Meta is the part of vm.json read outside the vm package; the field names
// match vm.CreateRequest's.
type Meta struct {
	Network        string         `json:"network"`
	AutostartOrder int            `json:"autostart_order"`
	AutostartDelay int            `json:"autostart_delay"`
	Backup         BackupSettings `json:"backup"`
	NetworkMAC     string         `json:"network_mac"`
	StackLinks     []StackLink    `json:"stack_links"`
	StackPorts     []int          `json:"stack_ports"`
	CloudAddress   string         `json:"cloud_address"`
}

func ParseMeta(data []byte) Meta {
	var meta Meta
	json.Unmarshal(data, &meta)
	return meta
}

// MetaFile is the host path of the VM's vm.json, "" when its disk mount
// is unknown.
func (v VM) MetaFile() string {
	if v.diskDir == "" {
		return ""
	}
	return filepath.Join(v.diskDir, "vm.json")
}

func containerName(c types.Container) string {
	if len(c.Names) == 0 {
		return c.ID[:min(12, len(c.ID))]
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// sniffOSType identifies a container as one of ours by the presence of the
// OS-specific data mount its start.sh template always creates, returning
// ok=false for anything else (e.g. unrelated containers on the same host).
func sniffOSType(mounts []types.MountPoint) (osType string, ok bool) {
	for _, m := range mounts {
		switch {
		case strings.HasSuffix(m.Destination, "/win_data"):
			return "Windows", true
		case strings.HasSuffix(m.Destination, "/lin_data"):
			return "Linux", true
		}
	}
	return "", false
}

// MarkOutdated sets Outdated on the VMs whose container a Modify+Save
// would change: created from an older build of the image, or with a
// start.sh from an older template. A container without the template label
// (created before it existed) counts as current; one without the ACPI
// stop label has a start.sh that predates that handling.
func MarkOutdated(ctx context.Context, cli *client.Client, vms []VM) {
	var imageID string
	if info, _, err := cli.ImageInspectWithRaw(ctx, ManagedImage); err == nil {
		imageID = info.ID
	}
	for i := range vms {
		v := &vms[i]
		v.Outdated = nil
		if imageID != "" && v.ImageID != "" && v.ImageID != imageID {
			v.Outdated = append(v.Outdated, "image")
		}
		if !v.ACPIStop || (v.Template != "" && v.Template != render.TemplateHash(v.OSType)) {
			v.Outdated = append(v.Outdated, "start.sh")
		}
	}
}
