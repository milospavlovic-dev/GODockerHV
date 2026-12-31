package docker

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
	"github.com/docker/go-connections/nat"
)

const (
	labelComposeProject = "com.docker.compose.project"
	labelComposeService = "com.docker.compose.service"
	labelComposeOneoff  = "com.docker.compose.oneoff"
	labelComposeDir     = "com.docker.compose.project.working_dir"
	// HelpersStack is the group our own helper containers are listed under.
	HelpersStack = "GODockerHV helpers"
)

// Container is the dashboard's view of one container that is not a VM.
type Container struct {
	Name       string  `json:"name"`
	Image      string  `json:"image"`
	State      string  `json:"state"`
	Status     string  `json:"status"`
	Project    string  `json:"project,omitempty"`
	Service    string  `json:"service,omitempty"`
	WorkingDir string  `json:"working_dir,omitempty"`
	Helper     bool    `json:"helper,omitempty"`
	Ports      []Port  `json:"ports,omitempty"`
	CPUPercent float64 `json:"cpu_percent,omitempty"`
	MemUsedMB  uint64  `json:"mem_used_mb,omitempty"`
	// Settings that give the container the host: "privileged",
	// "host network", "mounts /". Shown, never refused.
	Badges []string `json:"badges,omitempty"`

	id string
}

// Port is one published port: Public on the host, Private in the container.
type Port struct {
	IP      string `json:"ip,omitempty"`
	Public  uint16 `json:"public"`
	Private uint16 `json:"private"`
	Type    string `json:"type"`
}

// Stack is a compose project, or a lone container as a stack of one, or
// all of our helpers together.
type Stack struct {
	Name    string `json:"name"`
	Node    string `json:"node,omitempty"`
	Compose bool   `json:"compose,omitempty"`
	Helper  bool   `json:"helper,omitempty"`
	// Ours: a folder in the host's Stacks folder. Such a stack may have no
	// containers at all (State "down": never deployed, or taken down).
	Ours        bool        `json:"ours,omitempty"`
	HasRollback bool        `json:"has_rollback,omitempty"`
	State       string      `json:"state"`
	Containers  []Container `json:"containers"`
}

// isHelper says whether a container belongs to GODockerHV itself: netd,
// autostart, backup, locks and the short-lived jobs all run the managed
// image, and the long-lived ones carry the godockerhv- name prefix.
func isHelper(name, image string, labels map[string]string) bool {
	if strings.HasPrefix(name, "godockerhv-") || image == ManagedImage || strings.HasPrefix(image, ManagedImage+":") {
		return true
	}
	for k := range labels {
		if strings.HasPrefix(k, "godockerhv.") {
			return true
		}
	}
	return false
}

// ListContainers returns every container on the host that is not a VM,
// grouped into stacks. Ports of a stopped container come from its
// configuration (the list only has the bound ones); stats only for running
// ones.
func ListContainers(ctx context.Context, cli *client.Client) ([]Stack, error) {
	summaries, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	cs := []Container{}
	for _, s := range summaries {
		if _, vm := sniffOSType(s.Mounts); vm {
			continue
		}
		cs = append(cs, containerFromSummary(s))
	}

	var wg sync.WaitGroup
	for i := range cs {
		if cs[i].Helper {
			continue
		}
		wg.Add(1)
		go func(c *Container) {
			defer wg.Done()
			if info, err := cli.ContainerInspect(ctx, c.id); err == nil {
				c.Badges = badges(info)
				if c.State != "running" && info.HostConfig != nil {
					c.Ports = configuredPorts(info.HostConfig.PortBindings)
				}
			}
			if c.State != "running" {
				return
			}
			if st, err := FetchStats(ctx, cli, c.id); err == nil {
				c.CPUPercent, c.MemUsedMB = st.CPUPercent, st.MemUsedMB
			}
		}(&cs[i])
	}
	wg.Wait()
	return groupStacks(cs), nil
}

func badges(info types.ContainerJSON) []string {
	var b []string
	if hc := info.HostConfig; hc != nil {
		if hc.Privileged {
			b = append(b, "privileged")
		}
		if hc.NetworkMode.IsHost() {
			b = append(b, "host network")
		}
	}
	for _, m := range info.Mounts {
		if m.Type == "bind" && m.Source == "/" {
			b = append(b, "mounts /")
			break
		}
	}
	return b
}

// MarkOwnStacks marks the compose stacks that live in the host's Stacks
// folder (their working_dir is <stacksDir>/<name>) and adds the stack
// folders that have no containers.
func MarkOwnStacks(stacks []Stack, stacksDir string, folders []string) []Stack {
	if stacksDir == "" {
		return stacks
	}
	seen := map[string]bool{}
	for i := range stacks {
		s := &stacks[i]
		if !s.Compose || len(s.Containers) == 0 {
			continue
		}
		if path.Clean(s.Containers[0].WorkingDir) == path.Join(stacksDir, s.Name) {
			s.Ours = true
			seen[s.Name] = true
		}
	}
	for _, f := range folders {
		if !seen[f] {
			stacks = append(stacks, Stack{Name: f, Compose: true, Ours: true, State: "down", Containers: []Container{}})
		}
	}
	sort.SliceStable(stacks, func(i, j int) bool {
		if stacks[i].Helper != stacks[j].Helper {
			return !stacks[i].Helper
		}
		return strings.ToLower(stacks[i].Name) < strings.ToLower(stacks[j].Name)
	})
	return stacks
}

func containerFromSummary(s types.Container) Container {
	name := containerName(s)
	c := Container{
		Name:       name,
		Image:      s.Image,
		State:      s.State,
		Status:     s.Status,
		Project:    s.Labels[labelComposeProject],
		Service:    s.Labels[labelComposeService],
		WorkingDir: s.Labels[labelComposeDir],
		Helper:     isHelper(name, s.Image, s.Labels),
		id:         s.ID,
	}
	seen := map[Port]bool{}
	for _, p := range s.Ports {
		if p.PublicPort == 0 {
			continue
		}
		port := Port{Public: p.PublicPort, Private: p.PrivatePort, Type: p.Type}
		if seen[port] {
			continue // the same mapping on 0.0.0.0 and ::
		}
		seen[port] = true
		c.Ports = append(c.Ports, Port{IP: p.IP, Public: p.PublicPort, Private: p.PrivatePort, Type: p.Type})
	}
	sortPorts(c.Ports)
	return c
}

func configuredPorts(bindings nat.PortMap) []Port {
	var ports []Port
	seen := map[Port]bool{}
	for cp, bs := range bindings {
		priv, _ := strconv.Atoi(cp.Port())
		for _, b := range bs {
			pub, err := strconv.Atoi(b.HostPort)
			if err != nil || pub == 0 {
				continue
			}
			port := Port{Public: uint16(pub), Private: uint16(priv), Type: cp.Proto()}
			if seen[port] {
				continue
			}
			seen[port] = true
			port.IP = b.HostIP
			ports = append(ports, port)
		}
	}
	sortPorts(ports)
	return ports
}

func sortPorts(ports []Port) {
	sort.Slice(ports, func(i, j int) bool {
		if ports[i].Public != ports[j].Public {
			return ports[i].Public < ports[j].Public
		}
		return ports[i].Type < ports[j].Type
	})
}

// groupStacks puts compose containers under their project, every other
// container in a stack of its own, and all helpers in one stack.
func groupStacks(cs []Container) []Stack {
	byName := map[string]*Stack{}
	var order []string
	add := func(key string, st Stack, c Container) {
		s, ok := byName[key]
		if !ok {
			s = &st
			byName[key] = s
			order = append(order, key)
		}
		s.Containers = append(s.Containers, c)
	}
	for _, c := range cs {
		switch {
		case c.Helper:
			add("helper:", Stack{Name: HelpersStack, Helper: true}, c)
		case c.Project != "":
			add("compose:"+c.Project, Stack{Name: c.Project, Compose: true}, c)
		default:
			add("single:"+c.Name, Stack{Name: c.Name}, c)
		}
	}
	out := make([]Stack, 0, len(order))
	for _, key := range order {
		s := byName[key]
		sort.Slice(s.Containers, func(i, j int) bool { return s.Containers[i].Name < s.Containers[j].Name })
		s.State = stackState(s.Containers)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Helper != out[j].Helper {
			return !out[i].Helper
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// stackState is "running" when every container runs, "stopped" when all are
// off, else "partly" (also when one keeps restarting: it can be stopped).
func stackState(cs []Container) string {
	running, off := 0, 0
	for _, c := range cs {
		switch c.State {
		case "running":
			running++
		case "created", "exited", "dead", "removing":
			off++
		}
	}
	switch len(cs) {
	case off:
		return "stopped"
	case running:
		return "running"
	}
	return "partly"
}

// GetContainer resolves a container for the container actions. It is the
// boundary that keeps those actions off VMs (they must go through the VM
// path: guest shutdown, locks, autostart bookkeeping) and off our own
// helpers. A missing container returns Docker's own not-found error.
func GetContainer(ctx context.Context, cli *client.Client, name string) (types.ContainerJSON, error) {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return types.ContainerJSON{}, err
	}
	if err := refuseManaged(info); err != nil {
		return types.ContainerJSON{}, err
	}
	return info, nil
}

func refuseManaged(info types.ContainerJSON) error {
	name := strings.TrimPrefix(info.Name, "/")
	if _, vm := sniffOSType(info.Mounts); vm {
		return errdefs.InvalidParameter(fmt.Errorf("%s is a VM: use the VM actions", name))
	}
	var image string
	var labels map[string]string
	if info.Config != nil {
		image, labels = info.Config.Image, info.Config.Labels
	}
	if isHelper(name, image, labels) {
		return errdefs.InvalidParameter(fmt.Errorf("%s belongs to GODockerHV and cannot be changed here", name))
	}
	return nil
}

// StackContainers returns the names of a compose project's containers,
// after the same checks as GetContainer for each.
func StackContainers(ctx context.Context, cli *client.Client, project string) ([]string, error) {
	summaries, err := cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", labelComposeProject+"="+project)),
	})
	if err != nil {
		return nil, fmt.Errorf("listing containers of %s: %w", project, err)
	}
	var names []string
	for _, s := range summaries {
		name := containerName(s)
		if _, vm := sniffOSType(s.Mounts); vm || isHelper(name, s.Image, s.Labels) {
			return nil, errdefs.InvalidParameter(fmt.Errorf("stack %s contains %s, which belongs to GODockerHV", project, name))
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errdefs.NotFound(fmt.Errorf("stack %s not found", project))
	}
	return names, nil
}

// ContainerAction is start, stop or restart. Stop and restart use the
// container's own stop timeout.
func ContainerAction(ctx context.Context, cli *client.Client, name, action string) error {
	var err error
	switch action {
	case "start":
		err = cli.ContainerStart(ctx, name, container.StartOptions{})
	case "stop":
		err = cli.ContainerStop(ctx, name, container.StopOptions{})
	case "restart":
		err = cli.ContainerRestart(ctx, name, container.StopOptions{})
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", action, name, err)
	}
	return nil
}

// StackAction runs action on every container of a stack at once; the
// first error wins, the others still run. A start is repeated for the ones
// that failed as long as that helps.
func StackAction(ctx context.Context, cli *client.Client, names []string, action string) error {
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = ContainerAction(ctx, cli, n, action)
		}()
	}
	wg.Wait()
	// One that shares another's network can start only after it.
	for again := action == "start"; again; {
		again = false
		for i, n := range names {
			if errs[i] != nil {
				errs[i] = ContainerAction(ctx, cli, n, action)
				again = again || errs[i] == nil
			}
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
