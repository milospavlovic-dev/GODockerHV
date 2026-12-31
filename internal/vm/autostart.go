package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/docker/docker/client"
)

// SaveAutostart writes a VM's autostart order and delay into its vm.json;
// the container itself is not touched.
func SaveAutostart(ctx context.Context, cli *client.Client, node Node, name string, order, delay int) error {
	if err := ValidateAutostart(order, delay); err != nil {
		return err
	}
	_, err := updateMeta(ctx, cli, node, name, func(req *CreateRequest) error {
		req.AutostartOrder, req.AutostartDelay = order, delay
		return nil
	})
	return err
}

var metaMu sync.Mutex

// updateMeta changes some settings in a VM's vm.json, one change at a time:
// two at once would each write back the other's old value.
func updateMeta(ctx context.Context, cli *client.Client, node Node, name string, fn func(*CreateRequest) error) (CreateRequest, error) {
	metaMu.Lock()
	defer metaMu.Unlock()
	req, err := LoadMeta(ctx, cli, node, name)
	if err != nil {
		return req, fmt.Errorf("no saved config for %s: %w", name, err)
	}
	if err := fn(&req); err != nil {
		return req, err
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return req, fmt.Errorf("marshaling vm.json: %w", err)
	}
	if err := newFileOps(ctx, cli, node, node.DisksRoot).WriteFile(name+"/vm.json", data, 0o644); err != nil {
		return req, fmt.Errorf("writing vm.json of %s: %w", name, err)
	}
	return req, nil
}
