package web

import (
	"net/http"
	"testing"

	"dockerhv/internal/docker"
)

func TestSharedAddressNeedsAnAddressAndVMs(t *testing.T) {
	s := newTestServer(t)
	for ip, body := range map[string]any{
		"192.168.1.300": map[string]any{"vms": []string{"SQL1"}},
		"224.0.0.5":     map[string]any{"vms": []string{"SQL1"}},
		"fe80::1":       map[string]any{"vms": []string{"SQL1"}},
		"192.168.1.42":  map[string]any{"vms": []string{}},
		"192.168.1.43":  map[string]any{"vms": []string{"SQL1"}, "name": "two\nlines"},
	} {
		if rec := doRequest(s, "PUT", "/api/shared-addresses/"+ip, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s %v: got %d %s, want 400", ip, body, rec.Code, rec.Body)
		}
	}
}

func TestSharedGateway(t *testing.T) {
	vms := []docker.VM{
		{Name: "SQL1", LocalIP: "192.168.1.39", LocalGW: "192.168.1.1"},
		{Name: "SQL2", LocalIP: "192.168.1.40", LocalGW: "192.168.1.1"},
		{Name: "FAR", LocalIP: "10.0.0.5", LocalGW: "10.0.0.1"},
		{Name: "NAT"},
	}
	gw, err := sharedGateway(docker.SharedAddress{IP: "192.168.1.42", VMs: []string{"SQL1", "SQL2"}}, vms)
	if err != nil || gw != "192.168.1.1" {
		t.Errorf("got %q, %v", gw, err)
	}
	for _, a := range []docker.SharedAddress{
		{IP: "192.168.1.42", VMs: []string{"SQL1", "FAR"}},
		{IP: "192.168.1.42", VMs: []string{"NAT"}},
		{IP: "192.168.1.42", VMs: []string{"GONE"}},
		{IP: "10.0.0.5", VMs: []string{"SQL1"}},
	} {
		if _, err := sharedGateway(a, vms); err == nil {
			t.Errorf("%+v was accepted", a)
		}
	}
}
