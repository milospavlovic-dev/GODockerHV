package vm

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"
	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"

	"dockerhv/internal/docker"
	"dockerhv/internal/render"
)

// CreateRequest is everything the wizard collects before a VM can be built
// — one-to-one with the fields new-vm.sh's 8-step wizard state machine
// gathers before calling generate_vm().
type CreateRequest struct {
	OSType         string                 `json:"os_type"` // "Linux" | "Windows"
	Name           string                 `json:"name"`
	ISOFiles       []string               `json:"iso_files"` // basenames, relative to ISORepo
	DiskSize       string                 `json:"disk_size"`
	ExtraDiskSizes []string               `json:"extra_disk_sizes"`
	ExtraDiskIndex []int                  `json:"extra_disk_index,omitempty"` // N of each extra disk's <name>-dataN.qcow2; empty = 1, 2, 3…
	Cores          int                    `json:"cores"`
	Threads        int                    `json:"threads"`
	RAMGB          int                    `json:"ram_gb"`
	PortVNC        uint16                 `json:"port_vnc"`
	PortVNCRaw     uint16                 `json:"port_vnc_raw"` // native VNC (5900), published alongside noVNC
	PortRDP        uint16                 `json:"port_rdp"`
	PortSSH        uint16                 `json:"port_ssh"`
	Network        string                 `json:"network"`                   // Network.Name this VM is peered on; "" or "Docker" = isolated (today's default)
	NetworkMAC     string                 `json:"network_mac"`               // MAC for the peer NIC, generated once on first peer assignment and reused after — without it every VM's virtio-net-pci defaults to the same QEMU MAC, so the shared multicast segment can't tell them apart
	UUID           string                 `json:"uuid"`                      // machine UUID (-uuid), generated once and reused on every start — without it Linux/Windows templates regenerated a fresh one on every container start, which Windows could eventually read as different hardware and invalidate its activation
	Node           string                 `json:"node"`                      // Node.Name this VM runs on; "" or LocalNodeName = "This machine" (today's default)
	LocalIPs       []LocalIP              `json:"local_ips,omitempty"`       // static guest addresses for LocalIPNetworkName, one NIC each; kept when the VM moves to another network so switching back needs no retyping
	AutostartOrder int                    `json:"autostart_order,omitempty"` // position in the host's start sequence (internal/autostart); 0 = not ordered
	AutostartDelay int                    `json:"autostart_delay,omitempty"` // seconds to wait after this VM before starting the next
	Backup         *docker.BackupSettings `json:"backup,omitempty"`          // scheduled backups of this VM (internal/backupsched)
	StackLinks     []docker.StackLink     `json:"stack_links,omitempty"`     // stack networks the VM is on, kept by docker.SyncStackNetworks
	StackPorts     []int                  `json:"stack_ports,omitempty"`     // guest ports a stack reaches besides 22 and 3389 (stack-net.conf)
	CloudImage     string                 `json:"cloud_image,omitempty"`     // CloudImage.Key the disk was made from; "" = installed from ISO
	CloudUser      string                 `json:"cloud_user,omitempty"`      // the guest user cloud-init made
	CloudSSHKey    string                 `json:"cloud_ssh_key,omitempty"`   // that user's public key
	CloudAddress   string                 `json:"cloud_address,omitempty"`   // static address/prefix on a custom network
	CloudInit      *CloudInit             `json:"-"`                         // first boot only: the seed is written when set
	Cluster        string                 `json:"cluster,omitempty"`         // the k8s cluster this VM is a node of
	ClusterRole    string                 `json:"cluster_role,omitempty"`    // server | agent
	PortK8sAPI     uint16                 `json:"port_k8s_api,omitempty"`    // host port for the guest's 6443 (a cluster's server)
	K8sAPIHostIP   string                 `json:"k8s_api_host_ip,omitempty"` // where PortK8sAPI listens: 127.0.0.1 or 0.0.0.0
}

// LocalIP is one static guest address on a host network, for
// LocalIPNetworkName. The guest is configured by hand with it; the host
// routes and proxy-ARPs for it (see internal/netd).
type LocalIP struct {
	IP      string `json:"ip"`
	Gateway string `json:"gateway"`
}

var dataMountByOS = map[string]string{
	"Linux":   "lin_data",
	"Windows": "win_data",
}

// LoadMeta reads back the vm.json a prior Create wrote alongside a VM's
// disk, so a lost container (e.g. after `docker container prune`) can be
// recreated from it. vm.json lives in the node's DisksRoot (not VMsDir's
// start.sh bookkeeping folder), specifically so it survives whenever the
// disk survives: deleting a VM without also deleting its files (see
// handleDeleteVM) wipes the VMsDir folder unconditionally, but never
// touches DisksRoot. Goes through fileOps (not a raw os.ReadFile) since
// name's vm.json lives on node's own filesystem, which for a non-local
// node is only reachable through cli.
func LoadMeta(ctx context.Context, cli *client.Client, node Node, name string) (CreateRequest, error) {
	var req CreateRequest
	data, err := newFileOps(ctx, cli, node, node.DisksRoot).ReadFile(name + "/vm.json")
	if err != nil {
		return req, err
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return req, fmt.Errorf("parsing vm.json for %s on node %s: %w", name, node.Name, err)
	}
	return req, nil
}

// NameTaken reports whether a container with this name already exists,
// regardless of which project (old bash app or this one) created it —
// Docker container names are globally unique on the host.
func NameTaken(ctx context.Context, cli *client.Client, name string) (bool, error) {
	_, err := cli.ContainerInspect(ctx, name)
	if err == nil {
		return true, nil
	}
	if client.IsErrNotFound(err) {
		return false, nil
	}
	return false, err
}

// randomMAC generates a locally-administered unicast MAC (QEMU's own
// 52:54:00 prefix convention) for a VM's peer NIC.
func randomMAC() (string, error) {
	buf := make([]byte, 3)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", buf[0], buf[1], buf[2]), nil
}

// randomUUID generates an RFC 4122 v4 UUID for a VM's -uuid flag.
func randomUUID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]), nil
}

// vncPasswordChars avoids visually-ambiguous characters (0/O, 1/l/I) since a
// user has to read this off the dashboard and type it into a VNC client.
// Classic VNC's DES-based password auth only ever uses the first 8 bytes of
// whatever's supplied, so there's no benefit to generating anything longer.
const vncPasswordChars = "23456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func randomVNCPassword() (string, error) {
	// Bytes at or above the largest multiple of the alphabet size are
	// skipped, so every character is equally likely.
	limit := 256 - 256%len(vncPasswordChars)
	pw := make([]byte, 0, 8)
	buf := make([]byte, 16)
	for len(pw) < 8 {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) < limit && len(pw) < 8 {
				pw = append(pw, vncPasswordChars[int(b)%len(vncPasswordChars)])
			}
		}
	}
	return string(pw), nil
}

// ensureVNCPassword writes <name>/vnc.pwd (via diskFS, rooted at the
// node's DisksRoot) once, reused on every later recreate (same persistence
// model as the UUID/MAC generators below) — start.sh's qemu invocation
// reads it via `-object secret,...,file=.../vnc.pwd` so VNC/noVNC require
// this password: inside the container they listen on 0.0.0.0. Kept as a
// bare file next to the disk images, not a CreateRequest/vm.json field —
// vm.json round-trips
// back to the browser verbatim via GET .../config, and a password has no
// business in that response.
func ensureVNCPassword(diskFS fileOps, name string) error {
	pwPath := name + "/vnc.pwd"
	exists, err := diskFS.Exists(pwPath)
	if err != nil {
		return fmt.Errorf("checking for existing VNC password: %w", err)
	}
	if exists {
		return nil
	}
	pw, err := randomVNCPassword()
	if err != nil {
		return fmt.Errorf("generating VNC password: %w", err)
	}
	return diskFS.WriteFile(pwPath, []byte(pw), 0o600)
}

// ReadVNCPassword returns a VM's VNC/noVNC password, generated once by
// Create (see ensureVNCPassword) and stored as a bare file next to its
// disk images on node.
func ReadVNCPassword(ctx context.Context, cli *client.Client, node Node, name string) (string, error) {
	pw, err := newFileOps(ctx, cli, node, node.DisksRoot).ReadFile(name + "/vnc.pwd")
	if err != nil {
		return "", err
	}
	return string(pw), nil
}

// ListISOs lists the files directly under node's configured ISO repo (the
// wizard's ISO picker) — reached over SSH via internal/docker/remotefs.go
// for a non-local node.
func ListISOs(ctx context.Context, cli *client.Client, node Node) ([]string, error) {
	return newFileOps(ctx, cli, node, node.ISORepo).ReadDir("")
}

// BookkeepingDirExists reports whether name's start.sh bookkeeping
// directory already exists under node.VMsDir — a leftover from a prior
// Create that failed after mkdir but before ContainerCreate, treated as
// "name taken" the same way a live container would be.
func BookkeepingDirExists(ctx context.Context, cli *client.Client, node Node, name string) (bool, error) {
	return newFileOps(ctx, cli, node, node.VMsDir).Exists(name)
}

// DiskDirExists reports whether name already has a disk folder under
// node.DisksRoot. start.sh boots an existing qcow2 instead of making a new
// one, so a new VM with that name would take over the old VM's disk.
func DiskDirExists(ctx context.Context, cli *client.Client, node Node, name string) (bool, error) {
	return newFileOps(ctx, cli, node, node.DisksRoot).Exists(name)
}

// RemoveVMFiles deletes a VM's bookkeeping directory (start.sh, qmp.sock)
// under node.VMsDir and, with deleteDisk, its disk directory: diskDir, the
// one its container had mounted, or the one under node.DisksRoot when that
// is "" or not the VM's own folder.
func RemoveVMFiles(ctx context.Context, cli *client.Client, node Node, name, diskDir string, deleteDisk bool) error {
	var errs []error
	if deleteDisk {
		root := node.DisksRoot
		if path.IsAbs(diskDir) && path.Base(diskDir) == name {
			root = path.Dir(diskDir)
		}
		errs = append(errs, removeTree(ctx, cli, node, root, name))
	}
	errs = append(errs, removeTree(ctx, cli, node, node.VMsDir, name))
	return errors.Join(errs...)
}

// removeTree removes a VM's folder below root. The container's root made
// some of the files in it (the TPM's), which this app's user can't delete, so
// what is left goes through a helper container.
func removeTree(ctx context.Context, cli *client.Client, node Node, root, name string) error {
	if root == "" || ValidateName(name) != nil {
		return fmt.Errorf("the folder of %s was not deleted: its place on %s is not known", name, node.Name)
	}
	ops := newFileOps(ctx, cli, node, root)
	err := ops.RemoveAll(name)
	if err != nil && node.IsLocal() {
		err = docker.RemoteRemoveAll(ctx, cli, root, name)
	}
	if err != nil {
		return fmt.Errorf("deleting %s: %w", path.Join(root, name), err)
	}
	return nil
}

// ensureNetworkMAC generates req.NetworkMAC once (reused on every later
// recreate) — shared by the multicast-peer and LAN branches in Create,
// since either one attaches an extra NIC that needs a MAC unique per VM.
func ensureNetworkMAC(req *CreateRequest) error {
	if req.NetworkMAC != "" {
		return nil
	}
	mac, err := randomMAC()
	if err != nil {
		return fmt.Errorf("generating peer NIC MAC: %w", err)
	}
	req.NetworkMAC = mac
	return nil
}

// Create renders start.sh, creates the VM's own folders, and creates (but
// does not start) its Docker container — on node, which cli must already be
// connected to (see internal/docker.ClientManager). Returns the container
// name, same as the input Name, for convenience.
func Create(ctx context.Context, cli *client.Client, node Node, networks []Network, req CreateRequest) (name string, err error) {
	return create(ctx, cli, node, networks, req, req.Name)
}

// Replace makes a stopped VM's container anew from req. The VM keeps the
// container and files it has until the new ones are complete.
func Replace(ctx context.Context, cli *client.Client, node Node, networks []Network, req CreateRequest, autostart bool) error {
	if err := errors.Join(ValidateCreateRequest(req), checkFolders(node)); err != nil {
		return err
	}
	restoreFiles, err := SaveFiles(ctx, cli, node, req.Name)
	if err != nil {
		return err
	}
	newName := docker.NewContainerName(req.Name)
	if _, err := create(ctx, cli, node, networks, req, newName); err != nil {
		return errors.Join(err, restoreFiles())
	}
	if autostart {
		if err := docker.SetAutostart(ctx, cli, newName, true); err != nil {
			return errors.Join(fmt.Errorf("keeping start with system: %w", err), docker.RemoveNew(ctx, cli, req.Name), restoreFiles())
		}
	}
	err = docker.SwapVM(ctx, cli, req.Name)
	if errors.Is(err, docker.ErrNotSwapped) {
		return errors.Join(err, docker.RemoveNew(ctx, cli, req.Name), restoreFiles())
	}
	return err
}

// create makes the container under the name container, which differs from
// the VM's only in Replace.
func create(ctx context.Context, cli *client.Client, node Node, networks []Network, req CreateRequest, containerName string) (name string, err error) {
	// Recreate and network changes feed Create a vm.json read back from the
	// node's disk, not wizard input; on a remote node that file is writable
	// by whoever controls that host, so it gets the same check as the wizard.
	if err := ValidateCreateRequest(req); err != nil {
		return "", err
	}
	dataMount, ok := dataMountByOS[req.OSType]
	if !ok {
		return "", fmt.Errorf("unknown OS type %q", req.OSType)
	}
	if err := CheckNetworkKnown(networks, req.Network, node.Name); err != nil {
		return "", err
	}
	if err := checkFolders(node); err != nil {
		return "", err
	}

	// vmDir/diskDir are path STRINGS on node's own filesystem — used as
	// Docker bind-mount sources below, which the daemon resolves against
	// its own disk regardless of whether cli is local or SSH-tunneled, so
	// no special remote handling is needed there. Every direct filesystem
	// operation below (mkdir/read/write), which this process has no other
	// access to for a non-local node, goes through vmFS/diskFS instead.
	vmDir := filepath.Join(node.VMsDir, req.Name)
	diskDir := filepath.Join(node.DisksRoot, req.Name)
	vmFS := newFileOps(ctx, cli, node, node.VMsDir)
	diskFS := newFileOps(ctx, cli, node, node.DisksRoot)

	// 0o700, not 0o755: vmDir ends up holding qmp.sock, which start.sh chmods
	// 0666 so an unprivileged process (this app on the local node) can dial
	// it — a directory any local user (on node) could enter would turn
	// that into a QMP socket any local user could dial too. Root inside the
	// container (the common no-userns-remap case) still bypasses this via
	// DAC override, so it doesn't block anything Docker needs to do.
	hadVMDir, err := vmFS.Exists(req.Name)
	if err != nil {
		return "", err
	}
	hadDiskDir, err := diskFS.Exists(req.Name)
	if err != nil {
		return "", err
	}
	defer func() {
		// Left behind, they would refuse the next try with the same name.
		if err != nil && !hadVMDir && !hadDiskDir {
			if rerr := RemoveVMFiles(context.WithoutCancel(ctx), cli, node, req.Name, "", true); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	if err := vmFS.MkdirAll(req.Name, 0o700); err != nil {
		return "", fmt.Errorf("creating %s on node %s: %w", vmDir, node.Name, err)
	}
	if err := diskFS.MkdirAll(req.Name, 0o700); err != nil {
		return "", fmt.Errorf("creating %s on node %s: %w", diskDir, node.Name, err)
	}
	if err := ensureVNCPassword(diskFS, req.Name); err != nil {
		return "", err
	}

	if req.UUID == "" {
		uuid, err := randomUUID()
		if err != nil {
			return "", fmt.Errorf("generating machine UUID: %w", err)
		}
		req.UUID = uuid
	}

	data := render.Data{
		VMName:   req.Name,
		DiskSize: req.DiskSize,
		CPUCount: req.Cores * req.Threads,
		Cores:    req.Cores,
		Threads:  req.Threads,
		RAMMB:    req.RAMGB * 1024,
		UUID:     req.UUID,
	}
	for i, index := range req.diskIndex() {
		data.ExtraDisks = append(data.ExtraDisks, render.ExtraDisk{Index: index, Size: req.ExtraDiskSizes[i]})
	}
	for i, f := range req.ISOFiles {
		data.ISOFiles = append(data.ISOFiles, render.ISODrive{Index: i + 1, File: f})
	}
	var lanParentIface string
	for _, n := range networks {
		if n.Name != req.Network {
			continue
		}
		switch {
		case !n.Builtin: // custom multicast network
			// networks.json is only written through the validated API, but
			// it is a file on disk and this value lands unescaped in start.sh.
			if err := errors.Join(ValidateMcastAddr(n.McastAddr), ValidateMcastPort(n.McastPort)); err != nil {
				return "", fmt.Errorf("network %s in networks.json: %w", n.Name, err)
			}
			data.PeerMcastAddr = n.McastAddr
			data.PeerMcastPort = n.McastPort
			if err := ensureNetworkMAC(&req); err != nil {
				return "", err
			}
			data.PeerMAC = req.NetworkMAC
		case n.Name == LANNetworkName:
			// detectLANInterface (networks.go) reads /proc/net/route/etc.
			// directly off the machine dockerhv's own process runs on — it
			// has no way to detect a REMOTE node's physical NIC, so "Local
			// network" only ever makes sense for the local node. Node.
			if !node.IsLocal() {
				return "", fmt.Errorf("%q can't be set from here for host %q: open GODockerHV on that host and choose it there", LANNetworkName, node.Name)
			}
			data.LANEnabled = true
			if err := ensureNetworkMAC(&req); err != nil {
				return "", err
			}
			lanParentIface = n.Iface
		case n.Name == LocalIPNetworkName:
			// A remote node may have it too: handleSetVMNetwork checks that
			// the host runs GODockerHV, whose binary its netd needs.
			if len(req.LocalIPs) == 0 {
				return "", fmt.Errorf("%q needs an IP address and a gateway", LocalIPNetworkName)
			}
			if err := ensureNetworkMAC(&req); err != nil {
				return "", err
			}
			data.LocalIPMAC = req.NetworkMAC
		}
		break
	}

	if req.CloudImage != "" {
		data.CloudSeed = true
		if req.CloudInit != nil {
			if err := prepareCloudVM(ctx, cli, node, diskFS, req); err != nil {
				return "", err
			}
		}
	}

	// A zero-value port (e.g. an older/hand-edited vm.json missing a field)
	// must be skipped rather than published: Docker treats HostPort "0" as
	// "assign a random ephemeral port", not "don't publish this port" —
	// silently exposing a service on a port nobody chose or the dashboard
	// shows.
	// Local VMs publish on loopback only: the dashboard opens consoles via
	// localhost, and Docker-published ports bypass the host firewall, so a
	// 0.0.0.0 bind would expose noVNC/RDP/SSH to the whole LAN. Remote nodes
	// have no other way in, so they keep the all-interfaces bind.
	hostIP := "0.0.0.0"
	if node.IsLocal() {
		hostIP = "127.0.0.1"
	}
	portBindings := nat.PortMap{}
	exposedPorts := nat.PortSet{}
	addPort := func(containerPort string, hostPort uint16) {
		if hostPort == 0 {
			return
		}
		p := nat.Port(containerPort)
		exposedPorts[p] = struct{}{}
		portBindings[p] = []nat.PortBinding{{HostIP: hostIP, HostPort: strconv.Itoa(int(hostPort))}}
	}
	addPort("8006/tcp", req.PortVNC)
	addPort("5900/tcp", req.PortVNCRaw)
	addPort("3389/tcp", req.PortRDP)
	addPort("22/tcp", req.PortSSH)
	if req.PortK8sAPI != 0 {
		// The k8s API is guarded by the cluster's own certificates, so a
		// service-mode host may offer it to the network like a remote one.
		p := nat.Port("6443/tcp")
		exposedPorts[p] = struct{}{}
		apiIP := req.K8sAPIHostIP
		if apiIP == "" {
			apiIP = hostIP
		}
		portBindings[p] = []nat.PortBinding{{HostIP: apiIP, HostPort: strconv.Itoa(int(req.PortK8sAPI))}}
		data.K8sAPI = true
	}

	binds := []string{
		vmDir + ":/data",
		diskDir + ":/" + dataMount,
		node.ISORepo + ":/iso_repo",
	}

	hostConfig := &container.HostConfig{
		Binds:        binds,
		Mounts:       clockMounts(req.OSType),
		PortBindings: portBindings,
		Resources: container.Resources{
			Devices: []container.DeviceMapping{
				{PathOnHost: "/dev/kvm", PathInContainer: "/dev/kvm", CgroupPermissions: "rwm"},
			},
		},
	}
	if data.LANEnabled || data.LocalIPMAC != "" {
		// NET_ADMIN + /dev/net/tun: lets this container build its own
		// internal bridge (macvlan interface <-> tap for QEMU) — granted
		// only to VMs on "Local network", not by default.
		hostConfig.CapAdd = strslice.StrSlice{"NET_ADMIN"}
		hostConfig.Resources.Devices = append(hostConfig.Resources.Devices,
			container.DeviceMapping{PathOnHost: "/dev/net/tun", PathInContainer: "/dev/net/tun", CgroupPermissions: "rwm"})
	}

	// When LAN-enabled, the LAN network must be the ONE network specified at
	// ContainerCreate time (with its MAC pinned to the persisted
	// req.NetworkMAC) — that's the only place a custom MAC is reliably
	// honored (confirmed: NetworkConnect, attaching a network after
	// creation, ignores a custom MacAddress entirely — Docker's own CLI
	// doesn't even expose --mac-address for `network connect`, only for
	// creation). "bridge" is attached afterward via NetworkConnect instead
	// (no MAC needed there) — confirmed live this doesn't break Docker's own
	// port-publishing (SSH/RDP/noVNC still work with a non-bridge primary
	// network). The LAN network must already exist before this call, since
	// ContainerCreate references it by name.
	var networkingConfig *network.NetworkingConfig
	labels := map[string]string{docker.LabelACPIStop: "1", docker.LabelTemplate: render.TemplateHash(req.OSType)}
	if req.Cluster != "" {
		labels[docker.LabelCluster] = req.Cluster
	}
	switch {
	case data.LocalIPMAC != "":
		if _, err := docker.EnsureRoutedNetwork(ctx, cli); err != nil {
			return "", fmt.Errorf("ensuring routed network: %w", err)
		}
		networkingConfig = &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{
				docker.RoutedNetworkName: {MacAddress: req.NetworkMAC},
			},
		}
		labels[docker.LabelLocalIP] = req.LocalIPs[0].IP
		labels[docker.LabelLocalGateway] = req.LocalIPs[0].Gateway
	case data.LANEnabled:
		if _, err := docker.EnsureLANNetwork(ctx, cli, lanParentIface); err != nil {
			return "", fmt.Errorf("ensuring LAN network: %w", err)
		}
		networkingConfig = &network.NetworkingConfig{
			EndpointsConfig: map[string]*network.EndpointSettings{
				docker.LANNetworkName: {MacAddress: req.NetworkMAC},
			},
		}
	}

	if err := docker.RemoveNew(ctx, cli, req.Name); err != nil {
		return "", err
	}
	stopTimeout := docker.StopTimeoutSeconds
	config := &container.Config{
		Image:        docker.ManagedImage,
		Cmd:          []string{"/bin/bash", "/data/start.sh"},
		ExposedPorts: exposedPorts,
		Labels:       labels,
		StopTimeout:  &stopTimeout,
	}
	resp, err := cli.ContainerCreate(ctx, config, hostConfig, networkingConfig, nil, containerName)
	if err != nil && len(hostConfig.Mounts) > 0 && strings.Contains(err.Error(), hostZoneFile) {
		// A host without the file is on UTC, as the container is by itself.
		hostConfig.Mounts = nil
		resp, err = cli.ContainerCreate(ctx, config, hostConfig, networkingConfig, nil, containerName)
	}
	if err != nil {
		return "", fmt.Errorf("creating container: %w", err)
	}
	defer func() {
		if err != nil {
			// Without its start.sh and vm.json it could not start, and it
			// would keep the name.
			cli.ContainerRemove(context.WithoutCancel(ctx), resp.ID, container.RemoveOptions{Force: true})
		}
	}()

	if networkingConfig != nil {
		if err := cli.NetworkConnect(ctx, "bridge", resp.ID, nil); err != nil {
			return "", fmt.Errorf("attaching bridge network: %w", err)
		}
	}

	var startBuf bytes.Buffer
	if err := render.StartScript(&startBuf, req.OSType, data); err != nil {
		return "", fmt.Errorf("rendering start.sh: %w", err)
	}
	if err := vmFS.WriteFile(req.Name+"/start.sh", startBuf.Bytes(), 0o644); err != nil {
		return "", fmt.Errorf("writing start.sh on node %s: %w", node.Name, err)
	}
	if err := writeStackNetConf(vmFS, req); err != nil {
		return "", err
	}

	// Written only once the container actually exists, and into diskDir (see
	// LoadMeta) rather than vmDir: a Create that fails at ContainerCreate
	// above must not leave behind metadata that makes ListOrphans mistake
	// the failed attempt for a recoverable VM.
	metaBytes, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshaling vm.json: %w", err)
	}
	if err := diskFS.WriteFile(req.Name+"/vm.json", metaBytes, 0o644); err != nil {
		return "", fmt.Errorf("writing vm.json: %w", err)
	}

	return req.Name, nil
}

// checkFolders refuses a node with a folder missing: LoadConfig blanks one
// that isn't there now (a share that isn't mounted), and Docker would only
// say that the mount is invalid.
func checkFolders(node Node) error {
	for _, f := range []struct{ what, dir string }{{"disks", node.DisksRoot}, {"ISO", node.ISORepo}, {"VMs", node.VMsDir}} {
		if f.dir == "" {
			return fmt.Errorf("the %s folder of %s is not set or not there now (is its disk or share mounted?)", f.what, node.Name)
		}
	}
	return nil
}

const hostZoneFile = "/etc/localtime"

// clockMounts gives a Windows VM's container the time zone of its host.
// Windows reads the hardware clock as local time and QEMU's
// `-rtc base=localtime` follows the container's zone, which is UTC in the
// image: the guest would start hours off, too far for Kerberos. A Mount, not
// a Bind: Docker would make a directory on a host that lacks the file.
func clockMounts(osType string) []mount.Mount {
	if osType != "Windows" {
		return nil
	}
	return []mount.Mount{{Type: mount.TypeBind, Source: hostZoneFile, Target: hostZoneFile, ReadOnly: true}}
}

// prepareCloudVM writes the cloud-init seed and makes the boot disk from
// the host's cached image. Only on the first create: a recreate keeps both,
// and cloud-init sees the same instance-id (the UUID) and does not run again.
func prepareCloudVM(ctx context.Context, cli *client.Client, node Node, diskFS fileOps, req CreateRequest) error {
	img, err := LookupCloudImage(req.CloudImage)
	if err != nil {
		return err
	}
	files, err := CloudSeedFiles(req, *req.CloudInit)
	if err != nil {
		return err
	}
	if err := diskFS.MkdirAll(req.Name+"/seed", 0o700); err != nil {
		return fmt.Errorf("creating the cloud-init seed folder: %w", err)
	}
	for _, name := range []string{"meta-data", "user-data", "network-config"} {
		if err := diskFS.WriteFile(req.Name+"/seed/"+name, files[name], 0o600); err != nil {
			return fmt.Errorf("writing cloud-init %s: %w", name, err)
		}
	}
	return docker.PrepareCloudDisk(ctx, cli, node.DisksRoot, img.File, req.Name, req.DiskSize)
}
