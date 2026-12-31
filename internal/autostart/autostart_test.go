package autostart

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestPlanStartsWhatWasRunningInOrder(t *testing.T) {
	vms := []VM{
		{Name: "WIN1101", Order: 2},
		{Name: "DEB01", Order: 1, Delay: 60},
		{Name: "AAA", Order: 2},
		{Name: "MANUAL", Order: 3},            // stopped by hand: not in the record
		{Name: "UP", Order: 4, Running: true}, // already running
		{Name: "LEGACY"},                      // no order: Docker's own restart policy
	}
	was := map[string]bool{"WIN1101": true, "DEB01": true, "AAA": true, "UP": true, "LEGACY": true}
	got := Plan(vms, was)
	var names []string
	for _, v := range got {
		names = append(names, v.Name)
	}
	want := []string{"DEB01", "AAA", "WIN1101"}
	if len(names) != len(want) {
		t.Fatalf("Plan = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("Plan = %v, want %v", names, want)
			break
		}
	}
	if got[0].Delay != 60 {
		t.Errorf("DEB01 delay = %d, want 60", got[0].Delay)
	}
}

func TestPlanWithoutRecordStartsNothing(t *testing.T) {
	if got := Plan([]VM{{Name: "DEB01", Order: 1}}, map[string]bool{}); len(got) != 0 {
		t.Errorf("Plan = %v, want nothing for a fresh helper", got)
	}
}

func TestStateRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if got := loadState(path); len(got) != 0 {
		t.Errorf("loadState(missing) = %v, want empty", got)
	}
	saveState(path, map[string]bool{"DEB01": true, "WIN1101": true})
	got := loadState(path)
	if len(got) != 2 || !got["DEB01"] || !got["WIN1101"] {
		t.Errorf("loadState = %v, want DEB01 and WIN1101", got)
	}
}

func TestUnreadVMsThatRanStayInTheRecord(t *testing.T) {
	err := errors.New("not mounted")
	was := map[string]bool{"db": true, "web": true}
	got := unread([]VM{{Name: "db", Unread: err}, {Name: "web"}, {Name: "off", Unread: err}}, was)
	if len(got) != 1 || got[0].Name != "db" {
		t.Errorf("unread = %v, want db", got)
	}
}

func TestAVMSeenRunningIsNoLongerPending(t *testing.T) {
	pending := map[string]bool{"db": true, "web": true}
	running := map[string]bool{"web": true}
	keepPending(running, pending)
	if !running["db"] || !running["web"] {
		t.Errorf("record = %v, want both", running)
	}
	later := map[string]bool{} // web was stopped by hand
	keepPending(later, pending)
	if later["web"] || !later["db"] {
		t.Errorf("record = %v, want only db", later)
	}
}
