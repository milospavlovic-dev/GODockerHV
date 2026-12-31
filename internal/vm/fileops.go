package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/docker/docker/client"

	"dockerhv/internal/atomicfile"
	"dockerhv/internal/docker"
)

// fileOps abstracts the filesystem operations vm.Create/LoadMeta need
// against a node's own disk: a thin wrapper over os.* for the local node
// (today's exact behavior, byte-for-byte unchanged), or over
// internal/docker's throwaway-container helpers for a remote node reached
// over SSH — which gives this app no other filesystem access at all.
// relPath is always
// relative to the root a given fileOps was constructed with (a node's
// VMsDir or DisksRoot), matching how Remote* in internal/docker/remotefs.go
// already work.
type fileOps interface {
	MkdirAll(relPath string, mode uint32) error
	WriteFile(relPath string, content []byte, mode uint32) error
	ReadFile(relPath string) ([]byte, error)
	Exists(relPath string) (bool, error)
	RemoveAll(relPath string) error
	ReadDir(relPath string) ([]string, error)
	ReadSubdirs(relPath string) ([]string, error)
}

// newFileOps returns the local or remote implementation depending on node,
// rooted at root (pass node.VMsDir or node.DisksRoot — never a raw local
// path for a non-local node, since only the node's own filesystem is
// reachable through cli for it).
func newFileOps(ctx context.Context, cli *client.Client, node Node, root string) fileOps {
	if node.IsLocal() {
		return localFileOps{root: root}
	}
	return remoteFileOps{ctx: ctx, cli: cli, root: root}
}

type localFileOps struct{ root string }

func (l localFileOps) MkdirAll(relPath string, mode uint32) error {
	return os.MkdirAll(filepath.Join(l.root, relPath), os.FileMode(mode))
}

func (l localFileOps) WriteFile(relPath string, content []byte, mode uint32) error {
	path := filepath.Join(l.root, relPath)
	err := atomicfile.Write(path, content, os.FileMode(mode))
	if errors.Is(err, os.ErrPermission) {
		// The folder may belong to root while the file is ours.
		return os.WriteFile(path, content, os.FileMode(mode))
	}
	return err
}

func (l localFileOps) ReadFile(relPath string) ([]byte, error) {
	return os.ReadFile(filepath.Join(l.root, relPath))
}

func (l localFileOps) Exists(relPath string) (bool, error) {
	_, err := os.Stat(filepath.Join(l.root, relPath))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (l localFileOps) RemoveAll(relPath string) error {
	return os.RemoveAll(filepath.Join(l.root, relPath))
}

func (l localFileOps) ReadSubdirs(relPath string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(l.root, relPath))
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func (l localFileOps) ReadDir(relPath string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(l.root, relPath))
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

type remoteFileOps struct {
	ctx  context.Context
	cli  *client.Client
	root string
}

func (r remoteFileOps) MkdirAll(relPath string, mode uint32) error {
	return docker.RemoteMkdirAll(r.ctx, r.cli, r.root, relPath, mode)
}

func (r remoteFileOps) WriteFile(relPath string, content []byte, mode uint32) error {
	return docker.RemoteWriteFile(r.ctx, r.cli, r.root, relPath, content, mode)
}

func (r remoteFileOps) ReadFile(relPath string) ([]byte, error) {
	return docker.RemoteReadFile(r.ctx, r.cli, r.root, relPath)
}

func (r remoteFileOps) Exists(relPath string) (bool, error) {
	return docker.RemoteFileExists(r.ctx, r.cli, r.root, relPath)
}

func (r remoteFileOps) RemoveAll(relPath string) error {
	return docker.RemoteRemoveAll(r.ctx, r.cli, r.root, relPath)
}

func (r remoteFileOps) ReadSubdirs(relPath string) ([]string, error) {
	return docker.RemoteReadSubdirs(r.ctx, r.cli, r.root, relPath)
}

func (r remoteFileOps) ReadDir(relPath string) ([]string, error) {
	return docker.RemoteReadDir(r.ctx, r.cli, r.root, relPath)
}
