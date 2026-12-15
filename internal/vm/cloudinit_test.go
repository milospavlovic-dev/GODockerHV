package vm

import (
	"encoding/json"
	"strings"
	"testing"
)

func cloudReq() CreateRequest {
	return CreateRequest{
		OSType: "Linux", Name: "Dev_Box.1", DiskSize: "20G", Cores: 2, Threads: 1, RAMGB: 2,
		UUID:       "4db80786-1b4c-4ac3-929c-8ee120ecc3e2",
		CloudImage: "debian-13", CloudUser: "dev",
		CloudSSHKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample user@ws",
	}
}

func TestCloudSeedUserDataIsCloudConfigJSON(t *testing.T) {
	files, err := CloudSeedFiles(cloudReq(), CloudInit{PasswordHash: "$6$salt$hash"})
	if err != nil {
		t.Fatalf("CloudSeedFiles: %v", err)
	}
	ud := string(files["user-data"])
	if !strings.HasPrefix(ud, "#cloud-config\n") {
		t.Fatalf("user-data does not start with #cloud-config: %q", ud)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(ud, "#cloud-config\n")), &parsed); err != nil {
		t.Fatalf("user-data body is not JSON: %v", err)
	}
	if parsed["hostname"] != "dev-box-1" {
		t.Errorf("hostname = %v, want dev-box-1", parsed["hostname"])
	}
	user := parsed["users"].([]any)[0].(map[string]any)
	if user["name"] != "dev" || user["hashed_passwd"] != "$6$salt$hash" {
		t.Errorf("unexpected user %v", user)
	}
	var meta map[string]string
	if err := json.Unmarshal(files["meta-data"], &meta); err != nil || meta["instance-id"] != cloudReq().UUID {
		t.Errorf("meta-data instance-id must be the VM UUID: %s (%v)", files["meta-data"], err)
	}
}

func TestCloudSeedNeedsKeyOrPassword(t *testing.T) {
	req := cloudReq()
	req.CloudSSHKey = ""
	if _, err := CloudSeedFiles(req, CloudInit{}); err == nil {
		t.Errorf("a seed without key and password should be refused")
	}
}

func TestCloudSeedLocalIPGoesOutThroughItsGateway(t *testing.T) {
	req := cloudReq()
	req.Network = LocalIPNetworkName
	req.NetworkMAC = "52:54:00:AB:CD:EF"
	req.LocalIPs = []LocalIP{{IP: "192.168.1.61", Gateway: "192.168.1.1"}}
	files, err := CloudSeedFiles(req, CloudInit{LocalIPPrefix: 24})
	if err != nil {
		t.Fatalf("CloudSeedFiles: %v", err)
	}
	nc := string(files["network-config"])
	for _, want := range []string{`"192.168.1.61/24"`, `"via":"192.168.1.1"`, `"52:54:00:ab:cd:ef"`, `"use-routes":false`, `"addresses":["192.168.1.1"]`} {
		if !strings.Contains(nc, want) {
			t.Errorf("network-config lacks %s: %s", want, nc)
		}
	}
}

func TestValidateCloudRefusesBadInput(t *testing.T) {
	for name, mutate := range map[string]func(*CreateRequest){
		"root user":     func(r *CreateRequest) { r.CloudUser = "root" },
		"shell in user": func(r *CreateRequest) { r.CloudUser = "a;b" },
		"two keys":      func(r *CreateRequest) { r.CloudSSHKey += "\nssh-ed25519 AAAA x" },
		"windows":       func(r *CreateRequest) { r.OSType = "Windows" },
		"small disk":    func(r *CreateRequest) { r.DiskSize = "2G" },
		"unknown image": func(r *CreateRequest) { r.CloudImage = "arch" },
		"bad address":   func(r *CreateRequest) { r.CloudAddress = "10.0.0.1" },
	} {
		req := cloudReq()
		mutate(&req)
		if err := ValidateCreateRequest(req); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if err := ValidateCreateRequest(cloudReq()); err != nil {
		t.Errorf("valid cloud request refused: %v", err)
	}
}
