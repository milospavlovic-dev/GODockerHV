package docker

import "testing"

func TestBuildImageRebuildsFromFreshPackages(t *testing.T) {
	opts := buildOptions()
	if !opts.NoCache {
		t.Errorf("NoCache = false, want true: a cached apt-get layer means a rebuild installs no updates")
	}
	if !opts.PullParent {
		t.Errorf("PullParent = false, want true: the base image would never be refreshed")
	}
	if len(opts.Tags) != 1 || opts.Tags[0] != ManagedImage {
		t.Errorf("Tags = %v, want [%s]", opts.Tags, ManagedImage)
	}
}
