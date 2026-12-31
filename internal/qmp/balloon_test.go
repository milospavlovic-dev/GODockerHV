package qmp

import (
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestParseGuestStatsUsesAvailableAndRejectsStaleOrMissing(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	const gib = 1 << 30
	fresh := json.RawMessage(`{"last-update": 999998, "stats": {
		"stat-total-memory": 12884901888, "stat-available-memory": 8589934592,
		"stat-free-memory": 2147483648, "stat-disk-caches": 18446744073709551615}}`)
	total, used, ok := parseGuestStats(fresh, now)
	if !ok || total != 12*gib>>20 || used != 4*gib>>20 {
		t.Errorf("fresh stats = %d/%d MB ok=%v, want 4096/12288 MB from available memory", used, total, ok)
	}

	freeOnly := json.RawMessage(`{"last-update": 999998, "stats": {
		"stat-total-memory": 12884901888, "stat-available-memory": 18446744073709551615,
		"stat-free-memory": 2147483648}}`)
	if _, used, ok := parseGuestStats(freeOnly, now); !ok || used != 10*gib>>20 {
		t.Errorf("free-only stats: used = %d MB ok=%v, want 10240 MB from free memory", used, ok)
	}

	noDriver := json.RawMessage(`{"last-update": 0, "stats": {"stat-total-memory": 18446744073709551615}}`)
	if _, _, ok := parseGuestStats(noDriver, now); ok {
		t.Errorf("stats without a reporting driver were accepted")
	}

	stale := json.RawMessage(`{"last-update": 999000, "stats": {
		"stat-total-memory": 12884901888, "stat-available-memory": 8589934592}}`)
	if _, _, ok := parseGuestStats(stale, now); ok {
		t.Errorf("a report %s old was accepted", 1000*time.Second)
	}
}

func TestGuestMemoryGivesUpOnASilentQEMU(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan bool, 1)
	go func() {
		_, _, ok := GuestMemory(path, 50*time.Millisecond)
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Errorf("a silent socket gave figures")
		}
	case <-time.After(5 * time.Second):
		t.Errorf("GuestMemory waits for a QEMU that says nothing")
	}
}
