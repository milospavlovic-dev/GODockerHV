package docker

import "testing"

func TestRemoteBuildMatchesTheHostsOwnLabel(t *testing.T) {
	sum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	got, err := remoteBuild("v1.5-10-g5176b0c\n" + sum + "  /home/u/GODockerHV/dockerhv\n")
	if err != nil {
		t.Fatalf("remoteBuild: %v", err)
	}
	if want := "v1.5-10-g5176b0c+0123456789ab"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, out := range []string{"", "v1.5\n", "v1.5\nshort  /x\n", "\n" + sum + "  /x\n"} {
		if _, err := remoteBuild(out); err == nil {
			t.Errorf("%q accepted", out)
		}
	}
}
