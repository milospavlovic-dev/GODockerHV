package docker

import (
	"context"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// remotePathRe and remoteNameRe allow-list what remoteDetailsScript splices
// into a shell command: mount sources and container names reported by the
// remote host's Docker daemon.
var (
	remotePathRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	remoteNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// ApplyRemoteDetails fills in what applyInspectDetails reads from local
// files (vm.json's allocation and network, disk usage) for VMs on a remote
// host, with one SSH command for all of them. A VM whose files can't be
// read keeps its empty figures; err is set only when the host couldn't be
// asked.
func ApplyRemoteDetails(ctx context.Context, sshHost, password string, vms []VM) error {
	script := remoteDetailsScript(vms)
	if script == "" {
		return nil
	}
	out, err := RunSSHCommand(ctx, sshHost, password, script)
	if err != nil {
		return err
	}
	applyRemoteDetails(out, vms)
	return nil
}

func remoteDetailsScript(vms []VM) string {
	var b strings.Builder
	for _, v := range vms {
		if !remoteNameRe.MatchString(v.Name) || !remotePathRe.MatchString(v.diskDir) || strings.Contains(v.diskDir, "..") {
			continue
		}
		d := "'" + v.diskDir + "'"
		b.WriteString("printf '\\001%s\\n' '" + v.Name + "'; cat " + d + "/vm.json 2>/dev/null; printf '\\002'; stat -c '%s %n' " + d + "/*.qcow2 2>/dev/null; ")
	}
	if b.Len() == 0 {
		return ""
	}
	return b.String() + "true"
}

func applyRemoteDetails(out string, vms []VM) {
	byName := map[string]*VM{}
	for i := range vms {
		byName[vms[i].Name] = &vms[i]
	}
	for _, rec := range strings.Split(out, "\x01")[1:] {
		name, rest, _ := strings.Cut(rec, "\n")
		v := byName[name]
		meta, files, found := strings.Cut(rest, "\x02")
		if v == nil || !found || strings.TrimSpace(meta) == "" {
			continue
		}
		sizes := map[string]int64{}
		for _, line := range strings.Split(files, "\n") {
			sizeStr, file, ok := strings.Cut(line, " ")
			if !ok {
				continue
			}
			if size, err := strconv.ParseInt(sizeStr, 10, 64); err == nil {
				sizes[strings.TrimSuffix(path.Base(file), ".qcow2")] = size
			}
		}
		if alloc, ok := allocationFromMeta([]byte(meta), v.Name, func(base string) (int64, bool) {
			size, ok := sizes[base]
			return size, ok
		}); ok {
			v.Allocation = alloc
		}
		v.applyMeta([]byte(meta))
	}
}
