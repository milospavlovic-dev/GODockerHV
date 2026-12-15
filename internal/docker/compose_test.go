package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestStackFileRoundTripAndEditConflict(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	h := Host{}
	content := "services:\n  web:\n    image: nginx # it's 'quoted'\n"
	if err := h.WriteStackFile(ctx, dir, "web", content, "", true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "web", "data")); err != nil || !fi.IsDir() {
		t.Errorf("new stack has no data folder: %v", err)
	}
	if err := h.WriteStackFile(ctx, dir, "web", content, "", true); err == nil {
		t.Errorf("creating an existing stack did not fail")
	}
	file, got, hash, err := h.ReadStackFile(ctx, dir, "web")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if file != "compose.yaml" || got != content || hash != ContentHash(content) {
		t.Errorf("read back %q %q %q", file, got, hash)
	}
	if err := h.WriteStackFile(ctx, dir, "web", "services: {}\n", hash, false); err != nil {
		t.Fatalf("edit: %v", err)
	}
	err = h.WriteStackFile(ctx, dir, "web", "services: {x: {}}\n", hash, false)
	if !errors.Is(err, ErrChangedOnDisk) {
		t.Errorf("edit with a stale hash = %v, want ErrChangedOnDisk", err)
	}
}

func TestStackFoldersOnlyWithComposeFile(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a"), 0o755)
	os.WriteFile(filepath.Join(dir, "a", "docker-compose.yml"), []byte("services: {}\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "empty"), 0o755)
	os.WriteFile(filepath.Join(dir, "loose.yaml"), nil, 0o644)
	got, err := Host{}.StackFolders(context.Background(), dir)
	if err != nil {
		t.Fatalf("StackFolders: %v", err)
	}
	if !slices.Equal(got, []string{"a"}) {
		t.Errorf("got %v, want [a]", got)
	}
	none, err := Host{}.StackFolders(context.Background(), t.TempDir())
	if err != nil || len(none) != 0 {
		t.Errorf("empty folder: %v %v", none, err)
	}
}

func TestRemoteSuffixReportsTheCommandsExitCode(t *testing.T) {
	out, err := exec.Command("sh", "-c", "sh -c 'echo partial; exit 3'"+remoteRCSuffix).Output()
	if err != nil {
		t.Fatalf("running the suffix: %v", err)
	}
	got, rc := splitRC(string(out))
	if rc != 3 || got != "partial" {
		t.Errorf("got %q rc %d, want partial rc 3", got, rc)
	}
}

func TestSplitRCKeepsOutputAndExitCode(t *testing.T) {
	out, rc := splitRC("line 1\nline 2\n\n" + rcMarker + "3\n")
	if out != "line 1\nline 2" || rc != 3 {
		t.Errorf("got %q %d", out, rc)
	}
	if _, rc := splitRC("no marker"); rc != -1 {
		t.Errorf("missing marker rc = %d, want -1", rc)
	}
}

func TestMarkOwnStacksByWorkingDirAndFolders(t *testing.T) {
	stacks := []Stack{
		{Name: "gitea", Compose: true, Containers: []Container{{WorkingDir: "/st/gitea/"}}},
		{Name: "other", Compose: true, Containers: []Container{{WorkingDir: "/opt/other"}}},
		{Name: HelpersStack, Helper: true, Containers: []Container{{}}},
	}
	got := MarkOwnStacks(stacks, "/st", []string{"gitea", "fresh"})
	if len(got) != 4 {
		t.Fatalf("got %d stacks, want 4", len(got))
	}
	want := map[string]bool{"fresh": true, "gitea": true, "other": false}
	for _, s := range got[:3] {
		if s.Ours != want[s.Name] {
			t.Errorf("%s ours = %v", s.Name, s.Ours)
		}
	}
	if got[0].Name != "fresh" || got[0].State != "down" {
		t.Errorf("folder-only stack = %+v, want fresh and down", got[0])
	}
	if !got[3].Helper {
		t.Errorf("helpers not last")
	}
}
