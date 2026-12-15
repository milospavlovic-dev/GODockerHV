package docker

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func newHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("NewPublicKey: %v", err)
	}
	return key
}

func TestPasswordHostKeyIsPinnedOnFirstUse(t *testing.T) {
	SetKnownHostsFile(filepath.Join(t.TempDir(), "ssh_known_hosts"))
	defer SetKnownHostsFile("")
	first, other := newHostKey(t), newHostKey(t)

	if err := hostKeys.check("10.0.0.5:22", nil, first); err != nil {
		t.Fatalf("first connection refused: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, first); err != nil {
		t.Errorf("same key refused: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, other); err == nil {
		t.Errorf("a different key for a known host was accepted")
	}
	if err := hostKeys.check("10.0.0.5:2222", nil, other); err != nil {
		t.Errorf("another port is another host, got %v", err)
	}
	if got := hostKeys.algorithms("10.0.0.5:22"); len(got) != 1 || got[0] != ssh.KeyAlgoED25519 {
		t.Errorf("algorithms = %v, want [%s]", got, ssh.KeyAlgoED25519)
	}

	if err := ForgetHostKey("root@10.0.0.5"); err != nil {
		t.Fatalf("ForgetHostKey: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, other); err != nil {
		t.Errorf("a removed host's new key was refused: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:2222", nil, other); err != nil {
		t.Errorf("forgetting port 22 also dropped port 2222: %v", err)
	}
}

func TestPasswordHostRefusedWithoutKnownHostsFile(t *testing.T) {
	SetKnownHostsFile("")
	if err := hostKeys.check("10.0.0.5:22", nil, newHostKey(t)); err == nil {
		t.Errorf("a password host was accepted with nowhere to pin its key")
	}
}

func TestDamagedKnownHostsLineKeepsTheOtherPins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	a, b, other := newHostKey(t), newHostKey(t), newHostKey(t)
	if err := hostKeys.check("10.0.0.5:22", nil, a); err != nil {
		t.Fatalf("pinning 10.0.0.5: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	damaged := "10.0.0.7 ssh-ed25519 AAAAC3NzaC1lZDI1\n"
	if err := os.WriteFile(path, []byte(damaged+string(data)), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.6:22", nil, b); err != nil {
		t.Fatalf("pinning 10.0.0.6: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, other); err == nil {
		t.Errorf("a pin after the damaged line was forgotten: another key was accepted")
	}
	if err := hostKeys.check("10.0.0.7:22", nil, other); err == nil {
		t.Errorf("the host whose pin is damaged was trusted again on first use")
	}
}

func TestForgettingAHostClearsItsDamagedPin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	if err := os.WriteFile(path, []byte("10.0.0.7 ssh-ed25519 AAAAC3NzaC1lZDI1\n"), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.7:22", nil, newHostKey(t)); err == nil {
		t.Fatalf("a host with a damaged pin was trusted")
	}
	if err := ForgetHostKey("root@10.0.0.7"); err != nil {
		t.Fatalf("ForgetHostKey: %v", err)
	}
	if err := hostKeys.check("10.0.0.7:22", nil, newHostKey(t)); err != nil {
		t.Errorf("after the host was forgotten, its damaged pin still blocks it: %v", err)
	}
}

func TestRevokedKeyIsNotAPin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	good, revoked := newHostKey(t), newHostKey(t)
	if err := hostKeys.check("10.0.0.5:22", nil, good); err != nil {
		t.Fatalf("pinning: %v", err)
	}
	data, _ := os.ReadFile(path)
	line := "@revoked 10.0.0.5 " + string(ssh.MarshalAuthorizedKey(revoked))
	if err := os.WriteFile(path, append(data, []byte(line)...), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, revoked); err == nil {
		t.Errorf("a key listed as @revoked was accepted")
	}
}

func TestRevokedKeyIsRefusedOnFirstUseAndAfterTheHostIsForgotten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	revoked := newHostKey(t)
	line := "@revoked 10.0.0.5 " + string(ssh.MarshalAuthorizedKey(revoked))
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, revoked); err == nil {
		t.Errorf("a revoked key was pinned on the host's first connection")
	}
	if err := ForgetHostKey("root@10.0.0.5"); err != nil {
		t.Fatalf("ForgetHostKey: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, revoked); err == nil {
		t.Errorf("removing the host lifted the revocation of its key")
	}
}

func TestPinAfterACutOffLineIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	if err := os.WriteFile(path, []byte("10.0.0.7 ssh-ed25519 AAAAC3NzaC1lZDI1"), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.8:22", nil, newHostKey(t)); err != nil {
		t.Fatalf("first connection to 10.0.0.8: %v", err)
	}
	if err := hostKeys.check("10.0.0.8:22", nil, newHostKey(t)); err == nil {
		t.Errorf("10.0.0.8's pin was lost, a different key was trusted")
	}
}

func TestCertificateHostKeyIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	revoked := newHostKey(t)
	line := "@revoked * " + string(ssh.MarshalAuthorizedKey(revoked))
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	ca, err := ssh.NewSignerFromKey(caKey)
	if err != nil {
		t.Fatalf("NewSignerFromKey: %v", err)
	}
	cert := &ssh.Certificate{Key: revoked, CertType: ssh.HostCert, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatalf("SignCert: %v", err)
	}
	if err := hostKeys.check("10.0.0.9:22", nil, cert); err == nil {
		t.Errorf("a revoked key wrapped in a certificate was pinned")
	}
}

func TestUnknownHostIsNotAskedForCertificates(t *testing.T) {
	SetKnownHostsFile(filepath.Join(t.TempDir(), "ssh_known_hosts"))
	defer SetKnownHostsFile("")
	algos := hostKeys.algorithms("10.0.0.9:22")
	if len(algos) == 0 {
		t.Fatalf("an unknown host gets no algorithm list, so the client offers certificates too")
	}
	if !slices.Contains(algos, ssh.KeyAlgoRSA) {
		t.Errorf("an unknown host with only ssh-rsa can not be added: %v", algos)
	}
	for _, a := range algos {
		if strings.Contains(a, "cert") {
			t.Errorf("an unknown host is asked for %s", a)
		}
	}
}

func TestHostPinnedAsACertificateStillConnectsWithItsKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	hostKey := newHostKey(t)
	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	ca, err := ssh.NewSignerFromKey(caKey)
	if err != nil {
		t.Fatalf("NewSignerFromKey: %v", err)
	}
	cert := &ssh.Certificate{Key: hostKey, CertType: ssh.HostCert, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatalf("SignCert: %v", err)
	}
	if err := os.WriteFile(path, []byte("10.0.0.5 "+string(ssh.MarshalAuthorizedKey(cert))), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if algos := hostKeys.algorithms("10.0.0.5:22"); !slices.Equal(algos, []string{ssh.KeyAlgoED25519}) {
		t.Errorf("a host pinned as a certificate is asked for %v, want its plain key", algos)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, hostKey); err != nil {
		t.Errorf("the key inside the pinned certificate is refused: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, newHostKey(t)); err == nil {
		t.Errorf("a different key was accepted for a host pinned as a certificate")
	}
}

func TestRevokedLineAfterABOMOrACRIsSeen(t *testing.T) {
	for name, prefix := range map[string]string{"BOM": "\ufeff", "CR": "10.0.0.7 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\r"} {
		path := filepath.Join(t.TempDir(), "ssh_known_hosts")
		SetKnownHostsFile(path)
		revoked := newHostKey(t)
		if err := os.WriteFile(path, []byte(prefix+"@revoked * "+string(ssh.MarshalAuthorizedKey(revoked))), 0o600); err != nil {
			t.Fatalf("writing: %v", err)
		}
		if err := hostKeys.check("10.0.0.9:22", nil, revoked); err == nil {
			t.Errorf("%s: the revoked key was pinned", name)
		}
		SetKnownHostsFile("")
	}
}

func TestBOMInTheMiddleOfTheFileHidesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	pinned, revoked := newHostKey(t), newHostKey(t)
	content := "# hosts\n" +
		"\ufeff10.0.0.5 " + string(ssh.MarshalAuthorizedKey(pinned)) +
		"\ufeff@revoked * " + string(ssh.MarshalAuthorizedKey(revoked))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, newHostKey(t)); err == nil {
		t.Errorf("a pin after a BOM was not seen, another key was trusted")
	}
	if err := hostKeys.check("10.0.0.9:22", nil, revoked); err == nil {
		t.Errorf("an @revoked line after a BOM was not seen")
	}
}

func TestShortCutOffLineBlocksNoOtherHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_known_hosts")
	SetKnownHostsFile(path)
	defer SetKnownHostsFile("")
	pinned := newHostKey(t)
	if err := hostKeys.check("10.0.0.5:22", nil, pinned); err != nil {
		t.Fatalf("pinning: %v", err)
	}
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(data, "10.0.0"...), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	if err := hostKeys.check("10.0.0.5:22", nil, pinned); err != nil {
		t.Errorf("a cut-off line of another host blocks 10.0.0.5: %v", err)
	}
}

func TestLinesTheAppCanNotReadAreSkippedAndBlockNoHost(t *testing.T) {
	other := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newHostKey(t))))
	for name, line := range map[string]string{
		"damaged @revoked":     "@revoked * ssh-ed25519 AAAAC3Nz",
		"mistyped @revoked":    "@revokd 10.0.0.5 " + other,
		"bare @":               "@ 10.0.0.5 " + other,
		"two revoked keys":     "@revoked * " + other + " " + other,
		"revoked comment":      "@revoked * " + other + " old laptop",
		"hashed host":          "|1|c2FsdA==|aGFzaA== " + other,
		"wildcard host":        "10.0.0.* " + other,
		"several hosts":        "10.0.0.5,10.0.0.6 " + other,
		"pin with comment":     "10.0.0.5 " + other + " nas box",
		"glued pins":           "10.0.0.7 " + other[:30] + "10.0.0.8 " + other,
		"unclosed bracket":     "[10.010.0.0.8 " + other,
		"short, several hosts": "10.0.0.5,10.0.0.6 ssh-ed25519",
	} {
		path := filepath.Join(t.TempDir(), "ssh_known_hosts")
		SetKnownHostsFile(path)
		pinned := newHostKey(t)
		if err := hostKeys.check("10.0.0.5:22", nil, pinned); err != nil {
			t.Fatalf("%s: pinning: %v", name, err)
		}
		data, _ := os.ReadFile(path)
		if err := os.WriteFile(path, append(data, []byte(line+"\n")...), 0o600); err != nil {
			t.Fatalf("%s: writing: %v", name, err)
		}
		if err := hostKeys.check("10.0.0.5:22", nil, pinned); err != nil {
			t.Errorf("%s: the pinned host is blocked by a line the app skips: %v", name, err)
		}
		if err := hostKeys.check("10.0.0.5:22", nil, newHostKey(t)); err == nil {
			t.Errorf("%s: the pinned host took another key", name)
		}
		if err := hostKeys.check("10.0.0.9:22", nil, newHostKey(t)); err != nil {
			t.Errorf("%s: a new host is blocked by a line the app skips: %v", name, err)
		}
		if err := ForgetHostKey("root@10.0.0.5"); err != nil {
			t.Fatalf("%s: ForgetHostKey: %v", name, err)
		}
		if data, _ := os.ReadFile(path); !strings.Contains(string(data), line) {
			t.Errorf("%s: removing a host dropped a line the app skips", name)
		}
		SetKnownHostsFile("")
	}
}
