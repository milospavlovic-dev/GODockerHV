package docker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
)

// MaxComposeFile caps a compose file written from the dashboard: it travels
// base64-encoded as one argument of a shell command (Linux allows 128 KiB).
const MaxComposeFile = 64 << 10

// composeFiles are the names docker compose looks for, in its own order.
var composeFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

// ErrChangedOnDisk is returned when a compose file changed after the
// editor loaded it.
var ErrChangedOnDisk = errors.New("the file was changed on disk after it was opened: reload it and make the change again")

// Host is where stack files and docker compose live: the local machine
// (SSHHost empty) or a remote host over SSH.
type Host struct {
	SSHHost  string
	Password string
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const rcMarker = "__godockerhv_rc="

// remoteRCSuffix keeps the exit code before anything else runs: a plain
// "echo; echo $?" would report the first echo's 0.
const remoteRCSuffix = " 2>&1; rc=$?; echo; echo " + rcMarker + "$rc"

// run runs script with sh on the host, as the user the app (or the SSH
// login) runs as, so files it writes belong to that user. args become $1…
// It returns stdout and stderr together; a non-zero exit is an error
// carrying that output.
func (h Host) run(ctx context.Context, script string, args ...string) (string, error) {
	if h.SSHHost == "" {
		cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(lastLines(string(out), 5)))
		}
		return string(out), nil
	}
	var b strings.Builder
	b.WriteString("sh -c " + shellQuote(script) + " sh")
	for _, a := range args {
		b.WriteString(" " + shellQuote(a))
	}
	// The exit code goes into stdout, because the SSH runner drops the
	// output of a failed command.
	b.WriteString(remoteRCSuffix)
	out, err := RunSSHCommand(ctx, h.SSHHost, h.Password, b.String())
	if err != nil {
		return "", err
	}
	out, rc := splitRC(out)
	if rc != 0 {
		return out, fmt.Errorf("exit status %d: %s", rc, strings.TrimSpace(lastLines(out, 5)))
	}
	return out, nil
}

func splitRC(out string) (string, int) {
	i := strings.LastIndex(out, rcMarker)
	if i < 0 {
		return out, -1
	}
	rc, err := strconv.Atoi(strings.TrimSpace(out[i+len(rcMarker):]))
	if err != nil {
		rc = -1
	}
	return strings.TrimSuffix(out[:i], "\n\n"), rc
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ComposeVersion is the host's `docker compose version`, "" when the
// compose plugin is missing.
func (h Host) ComposeVersion(ctx context.Context) string {
	out, err := h.run(ctx, "docker compose version --short")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// PrepareStacksFolder creates dir if needed and checks that the app's user
// can write there.
func (h Host) PrepareStacksFolder(ctx context.Context, dir string) error {
	if _, err := h.run(ctx, `mkdir -p "$1" && t="$1/.godockerhv-check-$$" && : > "$t" && rm -f "$t"`, dir); err != nil {
		return fmt.Errorf("stacks folder %s can't be used: %w", dir, err)
	}
	return nil
}

// StackFolders lists the subfolders of dir that hold a compose file.
func (h Host) StackFolders(ctx context.Context, dir string) ([]string, error) {
	out, err := h.run(ctx, `cd "$1" || exit 1
for d in */; do
  d=${d%/}
  for f in `+strings.Join(composeFiles, " ")+`; do
    if [ -f "$d/$f" ]; then printf '%s\n' "$d"; break; fi
  done
done`, dir)
	if err != nil {
		return nil, fmt.Errorf("listing stacks in %s: %w", dir, err)
	}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

// findComposeScript sets $f to the stack folder's compose file, or to
// compose.yaml when it has none yet.
const findComposeScript = `d="$1/$2"; f="$d/compose.yaml"
for n in ` + "compose.yaml compose.yml docker-compose.yaml docker-compose.yml" + `; do
  if [ -f "$d/$n" ]; then f="$d/$n"; break; fi
done
`

// ReadStackFile returns a stack's compose file name and content, and a
// hash of the content that WriteStackFile checks against.
func (h Host) ReadStackFile(ctx context.Context, stacksDir, name string) (file, content, hash string, err error) {
	out, err := h.run(ctx, findComposeScript+`[ -f "$f" ] || { echo "no compose file in $d" >&2; exit 1; }
basename "$f"; base64 -w0 "$f"`, stacksDir, name)
	if err != nil {
		return "", "", "", fmt.Errorf("reading the compose file of %s: %w", name, err)
	}
	file, enc, _ := strings.Cut(strings.TrimSpace(out), "\n")
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil {
		return "", "", "", fmt.Errorf("reading the compose file of %s: %w", name, err)
	}
	return strings.TrimSpace(file), string(data), ContentHash(string(data)), nil
}

// ContentHash identifies a compose file's content for the editor's check.
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// WriteStackFile writes a stack's compose file. With create the stack's
// folder must not exist yet, and gets an empty data folder owned by the
// user (Docker would create a missing one as root, and then the user
// could not put files there); otherwise the file on disk must still hash to
// oldHash (ErrChangedOnDisk if not). The file is replaced by a rename, so
// docker compose never reads half of it, and keeps its mode; a new one is
// for its owner only, since compose files often hold passwords.
func (h Host) WriteStackFile(ctx context.Context, stacksDir, name, content, oldHash string, create bool) error {
	if len(content) > MaxComposeFile {
		return fmt.Errorf("the compose file is larger than %d KiB", MaxComposeFile>>10)
	}
	enc := base64.StdEncoding.EncodeToString([]byte(content))
	mode := "edit"
	if create {
		mode = "create"
	}
	out, err := h.run(ctx, findComposeScript+`if [ "$3" = create ]; then
  [ -e "$d" ] && { echo "a stack named $2 already exists" >&2; exit 1; }
  mkdir "$d" "$d/data" || exit 1
else
  [ -f "$f" ] || { echo "no compose file in $d" >&2; exit 1; }
  [ "$(sha256sum < "$f" | cut -d' ' -f1)" = "$4" ] || { echo CHANGED; exit 3; }
fi
[ -L "$f" ] && f=$(readlink -f "$f") # the link stays, its file is replaced
n="$f.godockerhv-new"; rm -f "$n"
if [ -f "$f" ]; then
  m=$(stat -c %a "$f") && { e=$(umask 077; cp -p "$f" "$n" 2>&1) || [ -f "$n" ] || { echo "$e" >&2; false; }; } && # no chown on some shares
  chmod u+w "$n"
else
  m=600; (umask 077; : > "$n")
fi && printf '%s' "$5" | base64 -d > "$n" && chmod "$m" "$n" && mv -f "$n" "$f" || { rm -f "$n"; exit 1; }`,
		stacksDir, name, mode, oldHash, enc)
	if err != nil {
		if strings.Contains(out, "CHANGED") {
			return ErrChangedOnDisk
		}
		return fmt.Errorf("writing the compose file of %s: %w", name, err)
	}
	return nil
}

// Compose runs docker compose for a stack in its own folder, with the
// folder name as project name, and returns its output.
func (h Host) Compose(ctx context.Context, stacksDir, name string, args ...string) (string, error) {
	return h.run(ctx, `d="$1/$2"; shift 2; cd "$d" && docker compose -p "$(basename "$d")" "$@"`,
		append([]string{stacksDir, name}, args...)...)
}

// CheckProject refuses a stack whose compose project already runs from
// another folder: compose knows a project only by its name, so an action on
// this stack would stop, replace or remove that one's containers. A folder
// that is gone doesn't count, so a Stacks folder can be moved.
func (h Host) CheckProject(ctx context.Context, cli *client.Client, stacksDir, name string) error {
	cs, err := projectContainers(ctx, cli, name)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, c := range cs {
		dir := c.Labels[labelComposeDir]
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		out, err := h.run(ctx, `if [ -d "$3" ] && ! [ "$3" -ef "$1/$2" ]; then echo other; else echo own; fi`, stacksDir, name, dir)
		if err != nil {
			return fmt.Errorf("checking which folder %s runs from: %w", name, err)
		}
		if strings.TrimSpace(out) == "other" {
			return fmt.Errorf("another compose project named %s runs from %s: rename one of them", name, dir)
		}
	}
	return nil
}

// DeleteStackFolder removes a stack's folder with everything in it. The
// containers write their data as whatever user they run as (often root), so
// this runs as root in a helper container that mounts the Stacks folder.
func DeleteStackFolder(ctx context.Context, cli *client.Client, stacksDir, name string) error {
	hc := &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeBind, Source: stacksDir, Target: "/stacks"}}}
	if _, err := runHelper(ctx, cli, hc, []string{"rm", "-rf", "--one-file-system", "/stacks/" + name}); err != nil {
		return fmt.Errorf("deleting the folder of %s: %w", name, err)
	}
	return nil
}

// rollbackRef is where the image a stack's service ran before an Update is
// kept: a tag, so Clean (which removes dangling images) leaves it alone.
// Stack and service are separate path components, so one stack's tags
// never match another's (stack "web" vs "web-app").
func rollbackRef(stack, service string) string {
	return rollbackRepo + "/" + refComponent(stack) + "/" + refComponent(service) + ":prev"
}

const rollbackRepo = "godockerhv-rollback"

// refComponentRe is Docker's grammar for one component of an image name.
var refComponentRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)

// refComponent makes name a valid image name component: as it is when it
// already is one, otherwise hex-encoded ("web_" or a service "a..b" would
// make an invalid reference and fail every Update).
func refComponent(name string) string {
	if refComponentRe.MatchString(name) {
		return name
	}
	return "h-" + hex.EncodeToString([]byte(name))
}

func rollbackFilter(stack string) filters.Args {
	return filters.NewArgs(filters.Arg("reference", rollbackRepo+"/"+refComponent(stack)+"/*"))
}

// ComposeImages is the image each service has in the stack's compose file,
// "" for one that is only built.
func (h Host) ComposeImages(ctx context.Context, stacksDir, name string) (map[string]string, error) {
	out, err := h.Compose(ctx, stacksDir, name, "config", "--format", "json")
	if err != nil {
		return nil, err
	}
	return parseComposeImages(out)
}

// parseComposeImages reads `compose config`, which may have warnings around
// it.
func parseComposeImages(out string) (map[string]string, error) {
	if i := strings.Index("\n"+out, "\n{"); i >= 0 {
		out = out[i:]
	}
	var cfg struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("reading the compose configuration: %w", err)
	}
	images := map[string]string{}
	for service, c := range cfg.Services {
		images[service] = c.Image
	}
	return images, nil
}

// KeepForRollback tags the images a stack runs, between the pull and the up
// of an Update: only then is it known whether the up will replace any, and
// still nothing is lost if it is cut off. All of them, so that Rollback goes
// back to one state; none when the Update brings nothing, so that the ones
// kept earlier stay. want is what ComposeImages returned. It returns
// "service: image" lines for the log.
func KeepForRollback(ctx context.Context, cli *client.Client, stack string, want map[string]string) ([]string, error) {
	cs, err := projectContainers(ctx, cli, stack)
	if err != nil {
		return nil, err
	}
	running := map[string]string{}
	replaces := false
	for _, c := range cs {
		// The up leaves `compose run` containers and services no longer in
		// the file as they are.
		service := c.Labels[labelComposeService]
		ref, defined := want[service]
		if !defined || strings.EqualFold(c.Labels[labelComposeOneoff], "true") {
			continue
		}
		running[service] = c.ImageID
		if ref == "" { // built, not pulled
			info, err := cli.ContainerInspect(ctx, c.ID)
			if err != nil {
				return nil, fmt.Errorf("inspecting %s: %w", service, err)
			}
			ref = info.Config.Image
		}
		img, _, err := cli.ImageInspectWithRaw(ctx, ref)
		if err != nil && !client.IsErrNotFound(err) {
			return nil, fmt.Errorf("looking up the image of %s: %w", service, err)
		}
		replaces = replaces || err != nil || img.ID != c.ImageID
	}
	if !replaces {
		return []string{"nothing: no service gets a new image"}, nil
	}
	var kept []string
	for service, id := range running {
		err := cli.ImageTag(ctx, id, rollbackRef(stack, service))
		if client.IsErrNotFound(err) {
			// An older one would take this service further back than the rest.
			cli.ImageRemove(ctx, rollbackRef(stack, service), image.RemoveOptions{})
			kept = append(kept, service+": its image is no longer on this host")
			continue
		}
		if err != nil {
			return kept, fmt.Errorf("keeping the image of %s for a rollback: %w", service, err)
		}
		kept = append(kept, fmt.Sprintf("%s: %s", service, shortID(id)))
	}
	sort.Strings(kept)
	return kept, nil
}

// RestoreRollback puts the images kept by an Update back under the
// names the services use, so the next `compose up` runs them again.
func RestoreRollback(ctx context.Context, cli *client.Client, stack string) ([]string, error) {
	cs, err := projectContainers(ctx, cli, stack)
	if err != nil {
		return nil, err
	}
	var restored []string
	for _, c := range cs {
		service := c.Labels[labelComposeService]
		if service == "" {
			continue
		}
		info, err := cli.ContainerInspect(ctx, c.ID)
		if err != nil || info.Config == nil {
			continue
		}
		if strings.Contains(info.Config.Image, "@") {
			// Docker can't tag a digest reference, and a pinned image did
			// not change in the Update anyway.
			restored = append(restored, fmt.Sprintf("%s: pinned by digest, left as it is", service))
			continue
		}
		prev, _, err := cli.ImageInspectWithRaw(ctx, rollbackRef(stack, service))
		if err != nil {
			continue
		}
		if err := cli.ImageTag(ctx, prev.ID, info.Config.Image); err != nil {
			return nil, fmt.Errorf("restoring the image of %s: %w", service, err)
		}
		restored = append(restored, fmt.Sprintf("%s: %s %s", service, info.Config.Image, shortID(prev.ID)))
	}
	if len(restored) == 0 {
		return nil, fmt.Errorf("no earlier images kept for %s: Rollback works after an Update", stack)
	}
	return restored, nil
}

// HasRollback says whether any image of stack is kept for a rollback.
func HasRollback(ctx context.Context, cli *client.Client, stack string) bool {
	imgs, err := cli.ImageList(ctx, image.ListOptions{
		Filters: rollbackFilter(stack),
	})
	return err == nil && len(imgs) > 0
}

// DropRollback removes the images a deleted stack kept for a rollback;
// an image still used elsewhere only loses that tag.
func DropRollback(ctx context.Context, cli *client.Client, stack string) {
	imgs, err := cli.ImageList(ctx, image.ListOptions{
		Filters: rollbackFilter(stack),
	})
	if err != nil {
		return
	}
	for _, img := range imgs {
		for _, ref := range img.RepoTags {
			if strings.HasPrefix(ref, rollbackRepo+"/"+refComponent(stack)+"/") {
				cli.ImageRemove(ctx, ref, image.RemoveOptions{})
			}
		}
	}
}

func projectContainers(ctx context.Context, cli *client.Client, stack string) ([]types.Container, error) {
	cs, err := cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", labelComposeProject+"="+stack)),
	})
	if err != nil {
		return nil, fmt.Errorf("listing containers of %s: %w", stack, err)
	}
	return cs, nil
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	return "(" + id + ")"
}

// JoinLog puts the lines of a step in front of compose's own output.
func JoinLog(parts ...string) string {
	var b bytes.Buffer
	for _, p := range parts {
		if p = strings.TrimRight(p, "\n"); p != "" {
			b.WriteString(p + "\n")
		}
	}
	return b.String()
}
