package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/client"
)

// RebuildAfterDays mirrors the bash app's check_image_age(): past this many
// days since the last build, the UI nudges the user to rebuild (Debian
// security updates etc. accumulate in the base image over time).
const RebuildAfterDays = 14

type ImageStatus struct {
	Exists       bool `json:"exists"`
	AgeDays      int  `json:"age_days"`
	NeedsRebuild bool `json:"needs_rebuild"`
}

// GetImageStatus reports whether the managed hypervisor image exists and
// how old it is — the same two checks the bash app's check_image_age() ran
// on every launch, now exposed for the dashboard to show as a banner
// instead of a blocking startup dialog.
func GetImageStatus(ctx context.Context, cli *client.Client) (ImageStatus, error) {
	info, _, err := cli.ImageInspectWithRaw(ctx, ManagedImage)
	if client.IsErrNotFound(err) {
		return ImageStatus{Exists: false, NeedsRebuild: true}, nil
	}
	if err != nil {
		return ImageStatus{}, err
	}

	var ageDays int
	if created, err := time.Parse(time.RFC3339Nano, info.Created); err == nil {
		ageDays = int(time.Since(created).Hours() / 24)
	}
	return ImageStatus{
		Exists:       true,
		AgeDays:      ageDays,
		NeedsRebuild: ageDays >= RebuildAfterDays,
	}, nil
}

// BuildImage builds the managed hypervisor image from dockerfileDir (the
// templates/ directory containing Dockerfile), tagging it ManagedImage —
// same as the bash app's `docker build -t debian13-hypervisor templates/`,
// via the SDK instead of shelling out. Returns the full build log.
func BuildImage(ctx context.Context, cli *client.Client, dockerfileDir string) (string, error) {
	buildContext, err := tarDirectory(dockerfileDir)
	if err != nil {
		return "", fmt.Errorf("packaging build context: %w", err)
	}

	resp, err := cli.ImageBuild(ctx, buildContext, buildOptions())
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var log bytes.Buffer
	decoder := json.NewDecoder(resp.Body)
	for {
		var msg struct {
			Stream string `json:"stream"`
			Error  string `json:"error"`
		}
		if err := decoder.Decode(&msg); err != nil {
			if err == io.EOF {
				break
			}
			return log.String(), err
		}
		log.WriteString(msg.Stream)
		if msg.Error != "" {
			log.WriteString(msg.Error)
			return log.String(), fmt.Errorf("build failed: %s", msg.Error)
		}
	}
	return log.String(), nil
}

// buildOptions turns off the layer cache and re-pulls the base image: the
// Dockerfile text never changes between rebuilds, so a cached build would
// reuse the old apt-get layer and the old debian:13-slim, and the rebuild
// the dashboard asks for every RebuildAfterDays would update nothing.
func buildOptions() types.ImageBuildOptions {
	return types.ImageBuildOptions{
		Tags:       []string{ManagedImage},
		Dockerfile: "Dockerfile",
		Remove:     true,
		NoCache:    true,
		PullParent: true,
	}
}

// tarDirectory packages dir into an uncompressed tar stream, the format
// ImageBuild expects for its build context.
func tarDirectory(dir string) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = rel
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}
