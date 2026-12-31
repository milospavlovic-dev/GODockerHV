package docker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteStackFileKeepsAPrivateFilePrivate(t *testing.T) {
	dir := t.TempDir()
	h := Host{}
	mode := func() os.FileMode {
		t.Helper()
		info, err := os.Stat(filepath.Join(dir, "web", "compose.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 1\n", "", true); err != nil {
		t.Fatal(err)
	}
	if mode() != 0o600 {
		t.Errorf("new file: %o, want 600", mode())
	}
	if err := os.Chmod(filepath.Join(dir, "web", "compose.yaml"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 2\n", ContentHash("a: 1\n"), false); err != nil {
		t.Fatal(err)
	}
	if _, content, _, err := h.ReadStackFile(t.Context(), dir, "web"); err != nil || content != "a: 2\n" || mode() != 0o640 {
		t.Errorf("after an edit: %q, %o, %v", content, mode(), err)
	}
}

func TestWriteStackFileEditsAReadOnlyFile(t *testing.T) {
	dir := t.TempDir()
	h := Host{}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 1\n", "", true); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "web", "compose.yaml")
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 2\n", ContentHash("a: 1\n"), false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("mode after an edit: %v, %v; want 0444", info.Mode(), err)
	}
}

func TestWriteStackFileKeepsALink(t *testing.T) {
	dir := t.TempDir()
	h := Host{}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 1\n", "", true); err != nil {
		t.Fatal(err)
	}
	link, real := filepath.Join(dir, "web", "compose.yaml"), filepath.Join(dir, "real.yaml")
	if err := os.Rename(link, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 2\n", ContentHash("a: 1\n"), false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(real)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(real)
	if to, err := os.Readlink(link); err != nil || to != real || string(data) != "a: 2\n" || info.Mode().Perm() != 0o600 {
		t.Errorf("link to %q (%v), file %q with mode %v", to, err, data, info.Mode())
	}
}

func TestWriteStackFileSaysWhyItFailed(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	dir := t.TempDir()
	h := Host{}
	if err := h.WriteStackFile(t.Context(), dir, "web", "a: 1\n", "", true); err != nil {
		t.Fatal(err)
	}
	stack := filepath.Join(dir, "web")
	os.Chmod(stack, 0o500)
	defer os.Chmod(stack, 0o700)
	err := h.WriteStackFile(t.Context(), dir, "web", "a: 2\n", ContentHash("a: 1\n"), false)
	if err == nil || !strings.Contains(err.Error(), "compose.yaml.godockerhv-new") {
		t.Errorf("error = %v, want cp's own words", err)
	}
}
