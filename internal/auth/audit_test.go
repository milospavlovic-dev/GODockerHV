package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditRecentNewestFirstAcrossRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	a := NewAuditLog(path)
	a.maxSize = 400
	for i := 0; i < 8; i++ {
		if err := a.Record(AuditEntry{User: "ana", Action: fmt.Sprintf("a%d", i), OK: true}); err != nil {
			t.Fatalf("Record %d: %v", i, err)
		}
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("no rotated file: %v", err)
	}
	if st, _ := os.Stat(path); st.Size() > a.maxSize {
		t.Errorf("audit.log is %d bytes, over %d", st.Size(), a.maxSize)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("audit.log mode %v, want 0600", st.Mode().Perm())
	}

	got, err := a.Recent(3)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	var actions []string
	for _, e := range got {
		actions = append(actions, e.Action)
	}
	if fmt.Sprint(actions) != "[a7 a6 a5]" {
		t.Errorf("Recent(3) = %v, want [a7 a6 a5]", actions)
	}
}

func TestAuditRecentWithoutFile(t *testing.T) {
	a := NewAuditLog(filepath.Join(t.TempDir(), "audit.log"))
	got, err := a.Recent(10)
	if err != nil || len(got) != 0 {
		t.Errorf("Recent on a missing file = %v, %v; want empty, nil", got, err)
	}
}

func TestAuditSurvivesHugeFieldsAndLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	huge := `{"action":"` + strings.Repeat("x", 2<<20) + `"}` + "\n"
	if err := os.WriteFile(path, []byte(huge), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	a := NewAuditLog(path)
	if err := a.Record(AuditEntry{Action: "Start", Target: strings.Repeat("<", 300000)}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	got, err := a.Recent(10)
	if err != nil {
		t.Fatalf("a line over 1 MB broke the read: %v", err)
	}
	if len(got) != 1 || got[0].Action != "Start" {
		t.Fatalf("Recent = %+v, want the one readable entry", got)
	}
	if len(got[0].Target) > auditFieldMax+len("…") {
		t.Errorf("a %d-byte target was recorded whole", len(got[0].Target))
	}
}
