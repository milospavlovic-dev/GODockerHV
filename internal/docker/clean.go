package docker

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"
)

// CleanStatus is what Clean would remove, and what Docker takes on the
// host's disk.
type CleanStatus struct {
	ImagesMB      uint64         `json:"images_mb"`
	ContainersMB  uint64         `json:"containers_mb"`
	VolumesMB     uint64         `json:"volumes_mb"`
	BuildCacheMB  uint64         `json:"build_cache_mb"`
	Dangling      []CleanImage   `json:"dangling"`
	Unused        []CleanImage   `json:"unused"`
	Stopped       []CleanStopped `json:"stopped"`
	ImagesTotal   int            `json:"images_total"`
	ContainersTot int            `json:"containers_total"`
}

type CleanImage struct {
	fullID string
	ID     string   `json:"id"`
	Tags   []string `json:"tags,omitempty"`
	SizeMB uint64   `json:"size_mb"`
}

type CleanStopped struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

const mb = 1024 * 1024

// keptImage: images the app itself needs, never offered for removal even
// when no container uses them: the VM image and the Rollback copies.
func keptImage(tags []string) bool {
	for _, t := range tags {
		if t == ManagedImage || strings.HasPrefix(t, ManagedImage+":") || strings.HasPrefix(t, "godockerhv-rollback/") {
			return true
		}
	}
	return false
}

func realTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		if t != "<none>:<none>" {
			out = append(out, t)
		}
	}
	return out
}

// cleanableStopped: a stopped container that is not a VM, not in a
// compose stack (compose start brings those back) and not one of our
// named helpers. Unnamed job helpers are included; the caller checks that
// nobody waits for them.
func cleanableStopped(c types.Container) bool {
	if c.State == "running" || c.State == "paused" || c.State == "restarting" {
		return false
	}
	if _, vm := sniffOSType(c.Mounts); vm {
		return false
	}
	if c.Labels[labelComposeProject] != "" {
		return false
	}
	return !strings.HasPrefix(containerName(c), "godockerhv-")
}

// GetCleanStatus reads Docker's disk use and what Clean would remove.
func GetCleanStatus(ctx context.Context, cli *client.Client) (CleanStatus, error) {
	du, err := cli.DiskUsage(ctx, types.DiskUsageOptions{})
	if err != nil {
		return CleanStatus{}, fmt.Errorf("reading Docker's disk use: %w", err)
	}
	st := CleanStatus{Dangling: []CleanImage{}, Unused: []CleanImage{}, Stopped: []CleanStopped{}, ImagesTotal: len(du.Images), ContainersTot: len(du.Containers)}
	st.ImagesMB = uint64(du.LayersSize) / mb
	for _, img := range du.Images {
		tags := realTags(img.RepoTags)
		// Layers shared with other images stay; only the image's own go.
		own := img.Size
		if img.SharedSize > 0 && img.SharedSize <= own {
			own -= img.SharedSize
		}
		ci := CleanImage{ID: imageShortID(img.ID), fullID: img.ID, Tags: tags, SizeMB: uint64(own) / mb}
		switch {
		case len(tags) == 0 && img.Containers <= 0:
			st.Dangling = append(st.Dangling, ci)
		case img.Containers == 0 && !keptImage(tags):
			st.Unused = append(st.Unused, ci)
		}
	}
	for _, c := range du.Containers {
		st.ContainersMB += uint64(c.SizeRw) / mb
		if cleanableStopped(*c) && (c.Labels[throwawayLabel] == "" || helperLeftOver(ctx, cli, *c)) {
			st.Stopped = append(st.Stopped, CleanStopped{Name: containerName(*c), Image: c.Image})
		}
	}
	for _, v := range du.Volumes {
		if v.UsageData != nil && v.UsageData.Size > 0 {
			st.VolumesMB += uint64(v.UsageData.Size) / mb
		}
	}
	for _, bc := range du.BuildCache {
		st.BuildCacheMB += uint64(bc.Size) / mb
	}
	sort.Slice(st.Unused, func(i, j int) bool { return st.Unused[i].SizeMB > st.Unused[j].SizeMB })
	sort.Slice(st.Stopped, func(i, j int) bool { return st.Stopped[i].Name < st.Stopped[j].Name })
	return st, nil
}

func imageShortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

type CleanResult struct {
	ContainersRemoved []string `json:"containers_removed"`
	ImagesRemoved     []string `json:"images_removed"`
	SpaceReclaimedMB  uint64   `json:"space_reclaimed_mb"`
	Errors            []string `json:"errors,omitempty"`
}

// Clean removes the stopped containers and images GetCleanStatus lists
// (the unused tagged images only with unused), then the build cache. The
// lists are read again here, not taken from the request, so nothing the
// preview did not offer is removed. VMs, stack containers, our helpers,
// the VM image and the Rollback copies are never touched.
func Clean(ctx context.Context, cli *client.Client, unused bool) (CleanResult, error) {
	res := CleanResult{ContainersRemoved: []string{}, ImagesRemoved: []string{}}
	st, err := GetCleanStatus(ctx, cli)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, c := range st.Stopped {
		if err := cli.ContainerRemove(ctx, c.Name, container.RemoveOptions{}); err != nil {
			errs = append(errs, fmt.Errorf("removing container %s: %w", c.Name, err))
			continue
		}
		res.ContainersRemoved = append(res.ContainersRemoved, c.Name)
	}
	images := st.Dangling
	if unused {
		images = append(images, st.Unused...)
	}
	for _, img := range images {
		// A tagged image goes tag by tag: by ID, Docker refuses an image
		// with several tags.
		refs := img.Tags
		if len(refs) == 0 {
			refs = []string{img.fullID}
		}
		removed := false
		for _, ref := range refs {
			del, err := cli.ImageRemove(ctx, ref, image.RemoveOptions{PruneChildren: true})
			if err != nil {
				if !client.IsErrNotFound(err) {
					errs = append(errs, fmt.Errorf("removing image %s: %w", ref, err))
				}
				continue
			}
			for _, d := range del {
				removed = removed || d.Deleted != ""
			}
		}
		if removed {
			res.ImagesRemoved = append(res.ImagesRemoved, label(img))
			res.SpaceReclaimedMB += img.SizeMB
		}
	}
	if b, err := cli.BuildCachePrune(ctx, types.BuildCachePruneOptions{}); err != nil {
		errs = append(errs, fmt.Errorf("removing the build cache: %w", err))
	} else if b != nil {
		res.SpaceReclaimedMB += b.SpaceReclaimed / mb
	}
	for _, e := range errs {
		res.Errors = append(res.Errors, e.Error())
	}
	return res, errors.Join(errs...)
}

func label(img CleanImage) string {
	if len(img.Tags) > 0 {
		return strings.Join(img.Tags, ", ")
	}
	return img.ID
}
