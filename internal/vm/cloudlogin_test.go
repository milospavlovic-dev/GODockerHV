package vm

import "testing"

func TestParseCloudLoginReadsKeysPasswordAndDNS(t *testing.T) {
	ud := []byte("#cloud-config\n" + `{"users":[{"name":"debian","ssh_authorized_keys":["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me","not a key"],"hashed_passwd":"$6$salt$hash"}]}` + "\n")
	nc := []byte(`{"version":2,"ethernets":{"slirp":{"dhcp4":true},"lan0":{"addresses":["192.168.1.71/24"],"nameservers":{"addresses":["1.1.1.1"]}}}}`)
	got, err := parseCloudLogin(ud, nc)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got.SSHKeys) != 1 || got.PasswordHash != "$6$salt$hash" || got.DNS != "1.1.1.1" {
		t.Errorf("got %+v", got)
	}
	got, err = parseCloudLogin(ud, []byte(`{"version":2,"ethernets":{"net1":{"addresses":["10.77.0.11/24"]}}}`))
	if err != nil || got.DNS != "" {
		t.Errorf("one-host network: %+v, %v", got, err)
	}
	if _, err := parseCloudLogin([]byte("#cloud-config\n{}"), nil); err == nil {
		t.Errorf("a seed without a user was accepted")
	}
}
