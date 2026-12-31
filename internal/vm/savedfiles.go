package vm

import (
	"context"
	"errors"
	"fmt"

	"github.com/docker/docker/client"
)

// SaveFiles reads the files Create writes for a VM's container, for a swap
// that may have to go back: the old container with the new start.sh would
// be neither. restore writes them back as they were.
func SaveFiles(ctx context.Context, cli *client.Client, node Node, name string) (restore func() error, err error) {
	return saveFiles(newFileOps(ctx, cli, node, node.VMsDir), newFileOps(ctx, cli, node, node.DisksRoot), name)
}

func saveFiles(vmFS, diskFS fileOps, name string) (restore func() error, err error) {
	type saved struct {
		ops  fileOps
		path string
		data []byte
	}
	var files []saved
	for _, f := range []saved{{ops: vmFS, path: name + "/start.sh"}, {ops: vmFS, path: name + "/" + stackNetConfFile}, {ops: diskFS, path: name + "/vm.json"}} {
		exists, err := f.ops.Exists(f.path)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		if f.data, err = f.ops.ReadFile(f.path); err != nil {
			return nil, fmt.Errorf("reading %s: %w", f.path, err)
		}
		files = append(files, f)
	}
	return func() error {
		var errs []error
		for _, f := range files {
			if err := f.ops.WriteFile(f.path, f.data, 0o644); err != nil {
				errs = append(errs, fmt.Errorf("putting %s back: %w", f.path, err))
			}
		}
		return errors.Join(errs...)
	}, nil
}
