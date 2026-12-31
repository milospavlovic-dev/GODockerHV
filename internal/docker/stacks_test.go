package docker

import (
	"testing"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/errdefs"
	"github.com/docker/go-connections/nat"
)

func TestGroupStacksByComposeProject(t *testing.T) {
	stacks := groupStacks([]Container{
		{Name: "gitea-db-1", Project: "gitea", State: "running"},
		{Name: "portainer", State: "running"},
		{Name: "godockerhv-netd", Helper: true, State: "running"},
		{Name: "gitea-app-1", Project: "gitea", State: "exited"},
		{Name: "Alpha", State: "exited"},
	})
	if len(stacks) != 4 {
		t.Fatalf("got %d stacks, want 4: %+v", len(stacks), stacks)
	}
	want := []string{"Alpha", "gitea", "portainer", HelpersStack}
	for i, w := range want {
		if stacks[i].Name != w {
			t.Errorf("stack %d = %q, want %q", i, stacks[i].Name, w)
		}
	}
	gitea := stacks[1]
	if !gitea.Compose || len(gitea.Containers) != 2 || gitea.Containers[0].Name != "gitea-app-1" {
		t.Errorf("gitea stack = %+v, want compose with app then db", gitea)
	}
	if gitea.State != "partly" {
		t.Errorf("gitea state = %q, want partly", gitea.State)
	}
	if stacks[0].Compose || stacks[0].State != "stopped" {
		t.Errorf("lone container stack = %+v, want not compose and stopped", stacks[0])
	}
	if !stacks[3].Helper {
		t.Errorf("helpers stack not marked as helper")
	}
}

func TestStackState(t *testing.T) {
	if s := stackState([]Container{{State: "running"}, {State: "running"}}); s != "running" {
		t.Errorf("all running = %q", s)
	}
	if s := stackState([]Container{{State: "exited"}, {State: "created"}}); s != "stopped" {
		t.Errorf("none running = %q", s)
	}
	if s := stackState([]Container{{State: "restarting"}}); s != "partly" {
		t.Errorf("a crashing container's stack = %q, want partly (it can be stopped)", s)
	}
	if s := stackState([]Container{{State: "running"}, {State: "restarting"}}); s != "partly" {
		t.Errorf("one running = %q", s)
	}
}

func TestIsHelperRecognisesOurContainers(t *testing.T) {
	if !isHelper("godockerhv-netd", "whatever", nil) {
		t.Errorf("godockerhv- name not a helper")
	}
	if !isHelper("keen_meitner", ManagedImage, nil) {
		t.Errorf("throwaway job on the managed image not a helper")
	}
	if !isHelper("x", "sha256:abc", map[string]string{"godockerhv.job.vm": "DEB01"}) {
		t.Errorf("job label not a helper")
	}
	if isHelper("portainer", "portainer/portainer-ce:latest", map[string]string{labelComposeProject: "p"}) {
		t.Errorf("a user's container counted as a helper")
	}
}

func TestContainerActionsRefuseVMsAndHelpers(t *testing.T) {
	vm := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{Name: "/DEB01"},
		Mounts:            []types.MountPoint{{Destination: "/lin_data"}},
		Config:            &container.Config{Image: ManagedImage},
	}
	if err := refuseManaged(vm); !errdefs.IsInvalidParameter(err) {
		t.Errorf("VM not refused as invalid: %v", err)
	}
	helper := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{Name: "/godockerhv-autostart"},
		Config:            &container.Config{Image: ManagedImage},
	}
	if err := refuseManaged(helper); !errdefs.IsInvalidParameter(err) {
		t.Errorf("helper not refused as invalid: %v", err)
	}
	user := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{Name: "/pihole"},
		Config:            &container.Config{Image: "pihole/pihole"},
	}
	if err := refuseManaged(user); err != nil {
		t.Errorf("user container refused: %v", err)
	}
}

func TestConfiguredPortsDropsDuplicatesAndUnpublished(t *testing.T) {
	ports := configuredPorts(nat.PortMap{
		"80/tcp":  {{HostIP: "0.0.0.0", HostPort: "8080"}, {HostIP: "::", HostPort: "8080"}},
		"53/udp":  {{HostPort: "53"}},
		"443/tcp": {{HostPort: ""}},
	})
	if len(ports) != 2 {
		t.Fatalf("got %+v, want 2 ports", ports)
	}
	if ports[0].Public != 53 || ports[0].Type != "udp" || ports[1].Public != 8080 || ports[1].Private != 80 {
		t.Errorf("ports = %+v", ports)
	}
}
