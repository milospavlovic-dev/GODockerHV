package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/docker/docker/client"
)

// CloudLogin is how a cloud-image VM's user logs in and which DNS server it
// was given, as its cloud-init seed wrote them: a VM made later the same
// way (a cluster's new node) gets the same.
type CloudLogin struct {
	SSHKeys      []string
	PasswordHash string
	DNS          string // only for Local IP; "" = none was written
}

// ReadCloudLogin reads name's seed on node.
func ReadCloudLogin(ctx context.Context, cli *client.Client, node Node, name string) (CloudLogin, error) {
	fs := newFileOps(ctx, cli, node, node.DisksRoot)
	ud, err := fs.ReadFile(name + "/seed/user-data")
	if err != nil {
		return CloudLogin{}, fmt.Errorf("reading the cloud-init seed of %s: %w", name, err)
	}
	nc, _ := fs.ReadFile(name + "/seed/network-config")
	return parseCloudLogin(ud, nc)
}

func parseCloudLogin(userData, networkConfig []byte) (CloudLogin, error) {
	var ud struct {
		Users []struct {
			Keys         []string `json:"ssh_authorized_keys"`
			HashedPasswd string   `json:"hashed_passwd"`
		} `json:"users"`
	}
	body := strings.TrimPrefix(string(userData), "#cloud-config\n")
	if err := json.Unmarshal([]byte(body), &ud); err != nil || len(ud.Users) == 0 {
		return CloudLogin{}, fmt.Errorf("the cloud-init seed has no user")
	}
	out := CloudLogin{PasswordHash: ud.Users[0].HashedPasswd}
	for _, k := range ud.Users[0].Keys {
		if ValidateSSHKey(k) == nil {
			out.SSHKeys = append(out.SSHKeys, k)
		}
	}
	var nc struct {
		Ethernets map[string]struct {
			Nameservers struct {
				Addresses []string `json:"addresses"`
			} `json:"nameservers"`
		} `json:"ethernets"`
	}
	if json.Unmarshal(networkConfig, &nc) == nil {
		if a := nc.Ethernets["lan0"].Nameservers.Addresses; len(a) > 0 {
			out.DNS = a[0]
		}
	}
	return out, nil
}
