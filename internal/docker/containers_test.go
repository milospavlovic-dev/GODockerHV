package docker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
)

func TestSniffOSTypeByDataMount(t *testing.T) {
	cases := map[string]string{
		"/win_data": "Windows",
		"/lin_data": "Linux",
	}
	for dest, want := range cases {
		mounts := []types.MountPoint{{Destination: "/data"}, {Destination: dest}}
		got, ok := sniffOSType(mounts)
		if !ok || got != want {
			t.Errorf("sniffOSType(%s) = %q, %v; want %q, true", dest, got, ok, want)
		}
	}

	if got, ok := sniffOSType([]types.MountPoint{{Destination: "/var/lib/postgresql/data"}}); ok {
		t.Errorf("sniffOSType(unrelated container) = %q, true; want not ours", got)
	}
	if _, ok := sniffOSType(nil); ok {
		t.Errorf("sniffOSType(no mounts) ok = true, want false")
	}
}

func TestContainerNameStripsSlashAndFallsBackToShortID(t *testing.T) {
	if got := containerName(types.Container{Names: []string{"/vm1"}, ID: "abc"}); got != "vm1" {
		t.Errorf("containerName(named) = %q, want vm1", got)
	}
	if got := containerName(types.Container{ID: "0123456789abcdef0123"}); got != "0123456789ab" {
		t.Errorf("containerName(unnamed) = %q, want 12-char ID prefix", got)
	}
	if got := containerName(types.Container{ID: "abc"}); got != "abc" {
		t.Errorf("containerName(short ID) = %q, want abc", got)
	}
}

func inspectFixture(policy container.RestartPolicyMode, ports nat.PortMap, mounts []types.MountPoint) types.ContainerJSON {
	return types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{
			HostConfig: &container.HostConfig{
				RestartPolicy: container.RestartPolicy{Name: policy},
				PortBindings:  ports,
			},
		},
		Mounts: mounts,
	}
}

func TestApplyInspectDetailsMapsGuestPortsToVMFields(t *testing.T) {
	ports := nat.PortMap{
		"8006/tcp": {{HostIP: "127.0.0.1", HostPort: "8010"}},
		"5900/tcp": {{HostIP: "127.0.0.1", HostPort: "5910"}},
		"3389/tcp": {{HostIP: "127.0.0.1", HostPort: "3390"}},
		"22/tcp":   {{HostIP: "127.0.0.1", HostPort: "2222"}},
		"9999/tcp": {{HostIP: "127.0.0.1", HostPort: "9999"}},
		"80/tcp":   {},
	}
	var vm VM
	applyInspectDetails(&vm, inspectFixture(container.RestartPolicyUnlessStopped, ports, nil), true)

	if vm.VNCPort != 8010 || vm.VNCRawPort != 5910 || vm.RDPPort != 3390 || vm.SSHPort != 2222 {
		t.Errorf("ports vnc/vncraw/rdp/ssh = %d/%d/%d/%d, want 8010/5910/3390/2222",
			vm.VNCPort, vm.VNCRawPort, vm.RDPPort, vm.SSHPort)
	}
	if !vm.Autostart {
		t.Errorf("Autostart = false for unless-stopped, want true")
	}
}

func TestApplyInspectDetailsAutostartFollowsRestartPolicy(t *testing.T) {
	cases := map[container.RestartPolicyMode]bool{
		container.RestartPolicyAlways:        true,
		container.RestartPolicyUnlessStopped: true,
		container.RestartPolicyOnFailure:     false,
		container.RestartPolicyDisabled:      false,
		"":                                   false,
	}
	for policy, want := range cases {
		var vm VM
		applyInspectDetails(&vm, inspectFixture(policy, nil, nil), true)
		if vm.Autostart != want {
			t.Errorf("restart policy %q: Autostart = %v, want %v", policy, vm.Autostart, want)
		}
	}
}

func TestApplyInspectDetailsReadsAllocationAndNetworkFromMounts(t *testing.T) {
	appDir, diskDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(diskDir, "vm.json"),
		[]byte(`{"disk_size":"64G","cores":2,"threads":1,"ram_gb":4,"network":"lab"}`), 0o644); err != nil {
		t.Fatalf("writing vm.json: %v", err)
	}
	mounts := []types.MountPoint{
		{Source: appDir, Destination: "/data"},
		{Source: diskDir, Destination: "/lin_data"},
	}
	vm := VM{Name: "vm1"}
	applyInspectDetails(&vm, inspectFixture("", nil, mounts), true)

	if vm.Allocation.Cores != 2 || vm.Allocation.RAMAllocMB != 4096 {
		t.Errorf("Allocation = %+v, want cores 2 / 4096 MB from vm.json", vm.Allocation)
	}
	if vm.Network != "lab" {
		t.Errorf("Network = %q, want lab", vm.Network)
	}
}

func TestApplyInspectDetailsToleratesMissingHostConfig(t *testing.T) {
	vm := VM{Name: "vm1"}
	applyInspectDetails(&vm, types.ContainerJSON{ContainerJSONBase: &types.ContainerJSONBase{}}, true)
	if vm.Autostart || vm.VNCPort != 0 {
		t.Errorf("VM = %+v, want untouched when HostConfig is nil", vm)
	}
}

func TestAutostartOrderInVMJSONCountsAsAutostart(t *testing.T) {
	var vm VM
	vm.applyMeta([]byte(`{"network":"lab","autostart_order":2,"autostart_delay":60}`))
	if !vm.Autostart || vm.AutostartOrder != 2 || vm.AutostartDelay != 60 || vm.Network != "lab" {
		t.Errorf("VM = %+v, want autostart, order 2, delay 60, network lab", vm)
	}
	var plain VM
	plain.applyMeta([]byte(`{"network":"lab"}`))
	if plain.Autostart || plain.AutostartOrder != 0 {
		t.Errorf("VM = %+v, want no autostart without an order", plain)
	}
}
