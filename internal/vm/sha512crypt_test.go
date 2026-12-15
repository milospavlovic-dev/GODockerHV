package vm

import (
	"strings"
	"testing"
)

func TestSHA512CryptMatchesGlibcVector(t *testing.T) {
	// From glibc's sha512crypt specification (default 5000 rounds).
	got := sha512Crypt("Hello world!", "saltstring")
	want := "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"
	if got != want {
		t.Errorf("sha512Crypt = %s, want %s", got, want)
	}
	// `openssl passwd -6 -salt abcdefgh 'Tajna123!'`
	got = sha512Crypt("Tajna123!", "abcdefgh")
	want = "$6$abcdefgh$jgOaG0ui1dXGpoJR19uThzRUN9klqhi6YNQM8Y1T4ijFcuoR4SqUutlKab5K8hQqBKvRKt0fZa.cuJ6bOvFn21"
	if got != want {
		t.Errorf("sha512Crypt = %s, want %s", got, want)
	}
}

func TestHashGuestPasswordUsesRandomSalt(t *testing.T) {
	a, err := HashGuestPassword("secret")
	if err != nil {
		t.Fatalf("HashGuestPassword: %v", err)
	}
	b, _ := HashGuestPassword("secret")
	if a == b {
		t.Errorf("two hashes of the same password are equal: %s", a)
	}
	if !strings.HasPrefix(a, "$6$") || strings.Contains(a, "secret") {
		t.Errorf("unexpected hash %s", a)
	}
}
