package render

import (
	"bytes"
	"strings"
	"testing"
)

func TestStartScriptLinux(t *testing.T) {
	var buf bytes.Buffer
	data := Data{
		VMName: "TESTVM", DiskSize: "64G",
		CPUCount: 4, Cores: 2, Threads: 2, RAMMB: 8192,
		ExtraDisks: []ExtraDisk{{Index: 1, Size: "32G"}},
		ISOFiles:   []ISODrive{{Index: 1, File: "debian.iso"}},
	}
	if err := StartScript(&buf, "Linux", data); err != nil {
		t.Fatalf("render error: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"/lin_data/TESTVM.qcow2",
		"64G",
		"-smp 4,sockets=1,cores=2,threads=2",
		"-m 8192",
		"/lin_data/TESTVM-data1.qcow2",
		`-drive "file=/iso_repo/debian.iso,media=cdrom,id=iso1,snapshot=on"`,
		"hostfwd=tcp:0.0.0.0:3389-:3389",
		"-object secret,id=vncpwd,format=raw,file=/lin_data/vnc.pwd",
		"-vnc 0.0.0.0:0,lossy=off,password-secret=vncpwd",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n--- full output ---\n%s", want, out)
		}
	}
}

func TestStartScriptWindows(t *testing.T) {
	var buf bytes.Buffer
	data := Data{VMName: "WINVM", DiskSize: "128G", CPUCount: 4, Cores: 2, Threads: 2, RAMMB: 8192}
	if err := StartScript(&buf, "Windows", data); err != nil {
		t.Fatalf("render error: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"/win_data/WINVM.qcow2",
		"hv_relaxed",
		"-tpmdev emulator,id=tpm0,chardev=chrtpm",
		"-object secret,id=vncpwd,format=raw,file=/win_data/vnc.pwd",
		"-vnc 0.0.0.0:0,lossy=off,password-secret=vncpwd",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n--- full output ---\n%s", want, out)
		}
	}
}

func TestStartScriptLocalIPBridgesVethByMAC(t *testing.T) {
	for _, osType := range []string{"Linux", "Windows"} {
		var buf bytes.Buffer
		data := Data{VMName: "LIPVM", DiskSize: "64G", CPUCount: 2, Cores: 2, Threads: 1, RAMMB: 4096, LocalIPMAC: "52:54:00:aa:bb:cc"}
		if err := StartScript(&buf, osType, data); err != nil {
			t.Fatalf("%s: render error: %v", osType, err)
		}
		out := buf.String()
		for _, want := range []string{
			`LIP_MAC="52:54:00:aa:bb:cc"`,
			`ip addr flush dev "$LIP_IFACE"`,
			"-netdev tap,id=netlip,ifname=tap-lip",
			"-device virtio-net-pci,netdev=netlip,mac=52:54:00:aa:bb:cc",
			"iptables -A OUTPUT -j DROP",
			"--dports 22,3389 -j SNAT --to-source 127.0.0.1",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output missing %q", osType, want)
			}
		}
		if strings.Contains(out, "macvlan") {
			t.Errorf("%s: Local IP output should not set up the macvlan bridge", osType)
		}
	}
}

func TestStartScriptWithoutLocalIPKeepsSlirpOutbound(t *testing.T) {
	var buf bytes.Buffer
	data := Data{VMName: "VM", DiskSize: "64G", CPUCount: 2, Cores: 2, Threads: 1, RAMMB: 4096}
	if err := StartScript(&buf, "Linux", data); err != nil {
		t.Fatalf("render error: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "iptables") || strings.Contains(out, "tap-lip") {
		t.Errorf("Local IP pieces rendered without LocalIPMAC")
	}
}

func TestStartScriptShutsGuestDownOnStop(t *testing.T) {
	for _, osType := range []string{"Linux", "Windows"} {
		var buf bytes.Buffer
		data := Data{VMName: "TESTVM", DiskSize: "64G", CPUCount: 2, Cores: 2, Threads: 1, RAMMB: 4096}
		if err := StartScript(&buf, osType, data); err != nil {
			t.Fatalf("%s: render error: %v", osType, err)
		}
		out := buf.String()
		if strings.Contains(out, "exec qemu-system") {
			t.Errorf("%s: QEMU must not replace the script as PID 1, or SIGTERM quits it without an ACPI shutdown", osType)
		}
		for _, want := range []string{
			"-qmp unix:/run/qmp-ctl.sock,server=on,wait=off",
			"trap guest_shutdown TERM INT",
			`"guest-shutdown"`,
			"trap force_stop USR1",
			`"system_powerdown"`,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: start.sh missing %q", osType, want)
			}
		}
	}
}

func TestTemplateHashTellsTemplatesApart(t *testing.T) {
	linux, windows := TemplateHash("Linux"), TemplateHash("Windows")
	if linux == "" || windows == "" {
		t.Fatalf("no hash for a known OS: linux=%q windows=%q", linux, windows)
	}
	if linux == windows {
		t.Errorf("Linux and Windows templates share hash %q", linux)
	}
	if TemplateHash("Linux") != linux {
		t.Errorf("hash of the same template changed between calls")
	}
	if h := TemplateHash("Plan9"); h != "" {
		t.Errorf("unknown OS got hash %q, want empty", h)
	}
}

// A space is allowed in ISO file names: the -drive argument must be quoted
// or the shell splits it and qemu never starts.
func TestStartScriptQuotesISOFileWithSpace(t *testing.T) {
	for _, osType := range []string{"Linux", "Windows"} {
		var buf bytes.Buffer
		data := Data{VMName: "VM", DiskSize: "8G", CPUCount: 1, Cores: 1, Threads: 1, RAMMB: 1024,
			ISOFiles: []ISODrive{{Index: 1, File: "Win 11.iso"}}}
		if err := StartScript(&buf, osType, data); err != nil {
			t.Fatalf("%s: render error: %v", osType, err)
		}
		if want := `-drive "file=/iso_repo/Win 11.iso,media=cdrom,id=iso1,snapshot=on"`; !strings.Contains(buf.String(), want) {
			t.Errorf("%s: output missing %q", osType, want)
		}
	}
}

func TestStartScriptCloudSeedOnlyForCloudVMs(t *testing.T) {
	render := func(cloud bool) string {
		var buf bytes.Buffer
		data := Data{VMName: "C1", DiskSize: "20G", CPUCount: 2, Cores: 2, Threads: 1, RAMMB: 2048, CloudSeed: cloud}
		if err := StartScript(&buf, "Linux", data); err != nil {
			t.Fatalf("render error: %v", err)
		}
		return buf.String()
	}
	seed := "driver=vvfat,node-name=seed,dir=/lin_data/seed,fat-type=16,label=cidata,read-only=on"
	if !strings.Contains(render(true), seed) {
		t.Errorf("a cloud VM's start.sh lacks the cidata seed drive")
	}
	if strings.Contains(render(false), "vvfat") {
		t.Errorf("an ISO VM's start.sh got a seed drive")
	}
}
