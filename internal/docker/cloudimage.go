package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

const cloudImagesMount = remoteHelperMount + "/.cloud-images"

// downloadScript fetches an image and its project's checksum list and keeps
// the file only when the checksum matches. It runs on the host the VM will
// live on, so a remote host downloads with its own internet.
const downloadScript = `
import sys, os, glob, hashlib, socket, time, urllib.request
url, sums, algo, name, d = sys.argv[1:6]
os.makedirs(d, exist_ok=True)
want = None
for line in urllib.request.urlopen(sums, timeout=60).read().decode().splitlines():
    parts = line.split()
    if len(parts) == 2 and parts[1].lstrip('*') == name:
        want = parts[0].lower()
if not want:
    sys.exit('the checksum list does not name ' + name)
h = hashlib.new(algo)
for old in glob.glob(os.path.join(glob.escape(d), '*.part')):
    if time.time() - os.path.getmtime(old) > 86400:
        os.remove(old)
# Its own file: another app may be downloading the same image.
tmp = os.path.join(d, name + '.' + socket.gethostname() + '.part')
r = urllib.request.urlopen(url, timeout=60)
total = int(r.headers.get('Content-Length') or 0)
done = last = 0
with open(tmp, 'wb') as out:
    while True:
        b = r.read(1 << 20)
        if not b:
            break
        out.write(b)
        h.update(b)
        done += len(b)
        if done - last >= 8 << 20:
            print('P', done, total, flush=True)
            last = done
if h.hexdigest() != want:
    os.remove(tmp)
    sys.exit('checksum mismatch: the download is damaged, try again')
os.replace(tmp, os.path.join(d, name))
print('P', done, total, flush=True)
`

// CloudImageFiles lists the images already downloaded on a host.
func CloudImageFiles(ctx context.Context, cli *client.Client, disksRoot string) ([]string, error) {
	out, err := runHelperArgv(ctx, cli, disksRoot, []string{"sh", "-c", "ls -1 " + cloudImagesMount + " 2>/dev/null || true"})
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSpace(out), "\n") {
		if f != "" && !strings.HasSuffix(f, ".part") {
			files = append(files, f)
		}
	}
	return files, nil
}

// DownloadCloudImage downloads url into the host's image cache as name,
// checked against the hash sumsURL lists for it, reporting progress as it
// goes. Arguments come from vm's fixed image list, never from a request.
func DownloadCloudImage(ctx context.Context, cli *client.Client, disksRoot, url, sumsURL, algo, name string, progress func(done, total int64)) error {
	resp, err := cli.ContainerCreate(ctx,
		&container.Config{
			Image:  ManagedImage,
			Cmd:    []string{"python3", "-u", "-c", downloadScript, url, sumsURL, algo, name, cloudImagesMount},
			Labels: map[string]string{throwawayLabel: "1"},
		},
		&container.HostConfig{Binds: []string{disksRoot + ":" + remoteHelperMount}},
		nil, nil, "",
	)
	if err != nil {
		return fmt.Errorf("creating download helper: %w", err)
	}
	defer removeHelper(ctx, cli, resp.ID)
	if err := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting download helper: %w", err)
	}
	logs, err := cli.ContainerLogs(ctx, resp.ID, container.LogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return fmt.Errorf("reading download progress: %w", err)
	}
	defer logs.Close()
	outR, outW := io.Pipe()
	var stderr strings.Builder
	go func() {
		_, err := stdcopy.StdCopy(outW, &stderr, logs)
		outW.CloseWithError(err)
	}()
	sc := bufio.NewScanner(outR)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 3 && f[0] == "P" && progress != nil {
			done, _ := strconv.ParseInt(f[1], 10, 64)
			total, _ := strconv.ParseInt(f[2], 10, 64)
			progress(done, total)
		}
	}
	statusCh, errCh := cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		return fmt.Errorf("waiting for download helper: %w", err)
	case st := <-statusCh:
		if st.StatusCode != 0 {
			msg := strings.TrimSpace(stderr.String())
			if i := strings.LastIndex(msg, "\n"); i >= 0 {
				msg = msg[i+1:]
			}
			if msg == "" {
				msg = "exit code " + strconv.FormatInt(st.StatusCode, 10)
			}
			return errors.New("downloading " + name + ": " + msg)
		}
	}
	return nil
}

// PrepareCloudDisk makes a VM's boot disk as a full copy of a cached image
// grown to size. A disk that already exists is never overwritten.
func PrepareCloudDisk(ctx context.Context, cli *client.Client, disksRoot, image, vmName, size string) error {
	const script = `set -e
src="$1/$2"; dst="$3/$4/$4.qcow2"
[ -f "$src" ] || { echo "the image is not downloaded on this host" >&2; exit 1; }
[ ! -e "$dst" ] || { echo "$dst already exists" >&2; exit 1; }
qemu-img convert -O qcow2 "$src" "$dst.part"
qemu-img resize -q "$dst.part" "$5"
mv "$dst.part" "$dst"`
	_, err := runHelperArgv(ctx, cli, disksRoot, []string{"sh", "-c", script, "sh", cloudImagesMount, image, remoteHelperMount, vmName, size})
	if err != nil {
		return fmt.Errorf("making the disk from %s: %w", image, err)
	}
	return nil
}
