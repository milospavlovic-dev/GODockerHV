package vm

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/docker/docker/client"
)

// SaveAutostart writes a VM's autostart order and delay into its vm.json;
// the container itself is not touched.
func SaveAutostart(ctx context.Context, cli *client.Client, node Node, name string, order, delay int) error {
	if err := ValidateAutostart(order, delay); err != nil {
		return err
	}
	req, err := LoadMeta(ctx, cli, node, name)
	if err != nil {
		return fmt.Errorf("no saved config for %s: %w", name, err)
	}
	if req.AutostartOrder == order && req.AutostartDelay == delay {
		return nil
	}
	req.AutostartOrder, req.AutostartDelay = order, delay
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling vm.json: %w", err)
	}
	if err := newFileOps(ctx, cli, node, node.DisksRoot).WriteFile(name+"/vm.json", data, 0o644); err != nil {
		return fmt.Errorf("writing vm.json of %s: %w", name, err)
	}
	return nil
}
