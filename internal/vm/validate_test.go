package vm

import "testing"

func TestValidateName(t *testing.T) {
	valid := []string{"vm1", "DCK-ARCH01", "a", "A_b.c-9", "my.network_1"}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v, want nil", name, err)
		}
	}

	invalid := []string{
		"", "-startswithdash", ".startswithdot", "has space",
		"../../etc/passwd", "vm;rm -rf /", "vm$(touch /tmp/x)", "vm`id`",
		"a/b",
	}
	for _, name := range invalid {
		if err := ValidateName(name); err == nil {
			t.Errorf("ValidateName(%q) = nil, want error", name)
		}
	}
}

func TestValidateDiskSize(t *testing.T) {
	valid := []string{"10G", "20M", "1T", "5k", "100"}
	for _, size := range valid {
		if err := ValidateDiskSize(size); err != nil {
			t.Errorf("ValidateDiskSize(%q) = %v, want nil", size, err)
		}
	}

	invalid := []string{"", "-10G", "10GB", "10G; touch /tmp/pwned #", "10G rm -rf /", "G10"}
	for _, size := range invalid {
		if err := ValidateDiskSize(size); err == nil {
			t.Errorf("ValidateDiskSize(%q) = nil, want error", size)
		}
	}
}

func TestValidateMAC(t *testing.T) {
	valid := []string{"52:54:00:12:34:56", "aa:bb:cc:dd:ee:ff"}
	for _, mac := range valid {
		if err := ValidateMAC(mac); err != nil {
			t.Errorf("ValidateMAC(%q) = %v, want nil", mac, err)
		}
	}

	invalid := []string{"", "not-a-mac", "52:54:00:12:34", "52:54:00:12:34:5g", "52-54-00-12-34-56"}
	for _, mac := range invalid {
		if err := ValidateMAC(mac); err == nil {
			t.Errorf("ValidateMAC(%q) = nil, want error", mac)
		}
	}
}

func TestValidateUUID(t *testing.T) {
	valid := []string{"12345678-1234-1234-1234-123456789abc", "ABCDEF01-2345-6789-ABCD-EF0123456789"}
	for _, uuid := range valid {
		if err := ValidateUUID(uuid); err != nil {
			t.Errorf("ValidateUUID(%q) = %v, want nil", uuid, err)
		}
	}

	invalid := []string{"", "not-a-uuid", "12345678-1234-1234-1234-123456789ab", "12345678123412341234123456789abc"}
	for _, uuid := range invalid {
		if err := ValidateUUID(uuid); err == nil {
			t.Errorf("ValidateUUID(%q) = nil, want error", uuid)
		}
	}
}

func TestValidateISOFilename(t *testing.T) {
	valid := []string{"debian.iso", "My ISO File.iso", "a_b-c.1", "Boot.iso"}
	for _, f := range valid {
		if err := ValidateISOFilename(f); err != nil {
			t.Errorf("ValidateISOFilename(%q) = %v, want nil", f, err)
		}
	}

	invalid := []string{
		"", "../../etc/passwd", "/etc/passwd", "x.iso; touch /tmp/pwned #",
		"x.iso`id`", "sub/dir.iso",
	}
	for _, f := range invalid {
		if err := ValidateISOFilename(f); err == nil {
			t.Errorf("ValidateISOFilename(%q) = nil, want error", f)
		}
	}
}

func TestValidateSSHHost(t *testing.T) {
	valid := []string{"host", "user@host", "user@host.example.com", "user@host:2222", "192.168.1.1", "user@192.168.1.1:22"}
	for _, h := range valid {
		if err := ValidateSSHHost(h); err != nil {
			t.Errorf("ValidateSSHHost(%q) = %v, want nil", h, err)
		}
	}

	invalid := []string{"", "-oProxyCommand=evil", "user@-host", "host; rm -rf /", "host`id`", "host$(id)"}
	for _, h := range invalid {
		if err := ValidateSSHHost(h); err == nil {
			t.Errorf("ValidateSSHHost(%q) = nil, want error", h)
		}
	}
}

func TestValidateMcastAddr(t *testing.T) {
	valid := []string{"239.1.1.1", "224.0.0.251"}
	for _, addr := range valid {
		if err := ValidateMcastAddr(addr); err != nil {
			t.Errorf("ValidateMcastAddr(%q) = %v, want nil", addr, err)
		}
	}

	invalid := []string{"", "not-an-ip", "192.168.1.1", "127.0.0.1", "ff02::1", "::ffff:239.1.1.1", "239.001.1.1"}
	for _, addr := range invalid {
		if err := ValidateMcastAddr(addr); err == nil {
			t.Errorf("ValidateMcastAddr(%q) = nil, want error", addr)
		}
	}
}

func validCreateRequest() CreateRequest {
	return CreateRequest{
		OSType:         "Linux",
		Name:           "testvm",
		DiskSize:       "20G",
		ExtraDiskSizes: []string{"10G"},
		ISOFiles:       []string{"debian.iso"},
		Cores:          1, Threads: 1, RAMGB: 1,
	}
}

func TestValidateCreateRequest(t *testing.T) {
	if err := ValidateCreateRequest(validCreateRequest()); err != nil {
		t.Errorf("valid request rejected: %v", err)
	}

	// Empty UUID/NetworkMAC are left for Create's own generator, not errors.
	req := validCreateRequest()
	req.UUID = ""
	req.NetworkMAC = ""
	if err := ValidateCreateRequest(req); err != nil {
		t.Errorf("request with empty uuid/network_mac rejected: %v", err)
	}

	cases := []struct {
		name string
		fn   func(*CreateRequest)
	}{
		{"name", func(r *CreateRequest) { r.Name = "../../etc/passwd" }},
		{"disk_size", func(r *CreateRequest) { r.DiskSize = "10G; touch /tmp/pwned #" }},
		{"extra_disk_sizes", func(r *CreateRequest) { r.ExtraDiskSizes = []string{"10G", "5G; rm -rf /"} }},
		{"iso_files", func(r *CreateRequest) { r.ISOFiles = []string{"../../etc/passwd"} }},
		{"uuid", func(r *CreateRequest) { r.UUID = "not-a-uuid; rm -rf /" }},
		{"network_mac", func(r *CreateRequest) { r.NetworkMAC = "not-a-mac; rm -rf /" }},
		{"cores", func(r *CreateRequest) { r.Cores = 0 }},
		{"threads", func(r *CreateRequest) { r.Threads = -1 }},
		{"ram_gb", func(r *CreateRequest) { r.RAMGB = 0 }},
	}
	for _, c := range cases {
		req := validCreateRequest()
		c.fn(&req)
		if err := ValidateCreateRequest(req); err == nil {
			t.Errorf("%s: malicious value accepted, want error", c.name)
		}
	}
}

func TestValidateLocalIPs(t *testing.T) {
	if err := ValidateLocalIPs([]LocalIP{{IP: "192.168.1.11", Gateway: "192.168.1.1"}}); err != nil {
		t.Errorf("valid entry rejected: %v", err)
	}
	if err := ValidateLocalIPs(nil); err != nil {
		t.Errorf("empty list rejected: %v", err)
	}
	bad := []LocalIP{
		{IP: "192.168.1.11; reboot", Gateway: "192.168.1.1"},
		{IP: "fd00::5", Gateway: "fd00::1"},
		{IP: "::ffff:192.168.1.11", Gateway: "192.168.1.1"},
		{IP: "192.168.1.11", Gateway: ""},
		{IP: "127.0.0.5", Gateway: "127.0.0.1"},
		{IP: "224.0.0.5", Gateway: "192.168.1.1"},
		{IP: "0.0.0.0", Gateway: "192.168.1.1"},
	}
	for _, l := range bad {
		if err := ValidateLocalIPs([]LocalIP{l}); err == nil {
			t.Errorf("%+v accepted", l)
		}
	}
	two := []LocalIP{{IP: "192.168.1.11", Gateway: "192.168.1.1"}, {IP: "192.168.1.12", Gateway: "192.168.1.1"}}
	if err := ValidateLocalIPs(two); err == nil {
		t.Errorf("two entries accepted")
	}
}

func TestValidateMcastPortRange(t *testing.T) {
	for port, ok := range map[int]bool{0: false, -5: false, 1: true, 5000: true, 65535: true, 65536: false, 99999: false} {
		if err := ValidateMcastPort(port); (err == nil) != ok {
			t.Errorf("ValidateMcastPort(%d) = %v, want ok=%v", port, err, ok)
		}
	}
}
