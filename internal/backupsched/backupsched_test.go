package backupsched

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

func TestNextSkipsDaysOffAndTodaysPassedSlot(t *testing.T) {
	loc := time.FixedZone("test", 3600)
	// 2026-12-05 is a Saturday.
	sat := time.Date(2026, 12, 5, 3, 0, 0, 0, loc)
	weekdays := vm.BackupSchedule{Time: "02:00", Days: []int{1, 2, 3, 4, 5}}
	if got, want := Next(weekdays, sat), time.Date(2026, 12, 7, 2, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("Next weekdays = %v, want %v", got, want)
	}
	daily := vm.BackupSchedule{Time: "02:00", Days: []int{0, 1, 2, 3, 4, 5, 6}}
	if got, want := Next(daily, sat), time.Date(2026, 12, 6, 2, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("Next daily after the slot = %v, want %v", got, want)
	}
	before := time.Date(2026, 12, 5, 1, 59, 0, 0, loc)
	if got, want := Next(daily, before), time.Date(2026, 12, 5, 2, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("Next daily before the slot = %v, want %v", got, want)
	}
	exactly := time.Date(2026, 12, 5, 2, 0, 0, 0, loc)
	if got := Next(daily, exactly); !got.After(exactly) {
		t.Errorf("Next at the slot itself = %v, must be a later one", got)
	}
	saturday := vm.BackupSchedule{Time: "02:00", Days: []int{6}}
	if got, want := Next(saturday, sat), time.Date(2026, 12, 12, 2, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("Next weekly = %v, want %v", got, want)
	}
}

func TestPlanTakesIncludedByAutostartOrderThenName(t *testing.T) {
	on := docker.BackupSettings{Enabled: true}
	got := Plan([]VM{
		{Name: "zeta", Settings: on},
		{Name: "alpha", Settings: on},
		{Name: "second", Order: 2, Settings: on},
		{Name: "first", Order: 1, Settings: on},
		{Name: "excluded", Order: 1},
	})
	var names []string
	for _, v := range got {
		names = append(names, v.Name)
	}
	if fmt.Sprint(names) != "[first second alpha zeta]" {
		t.Errorf("Plan = %v", names)
	}
}

func TestTurnedOffOnlyWhenTheConfigSaysSo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	r := &runner{configPath: path}
	for content, want := range map[string]bool{
		`{}`:      true,
		`{broken`: false,
		`{"backup_schedule":{"time":"02:00","days":[1]}}`: false,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := r.turnedOff(); got != want {
			t.Errorf("%s: turnedOff = %v, want %v", content, got, want)
		}
	}
	os.Remove(path)
	if r.turnedOff() {
		t.Errorf("a missing config.json reads as turned off")
	}
}

func TestResumeReportsWhatALongPauseCost(t *testing.T) {
	dir := t.TempDir()
	r := &runner{statusPath: filepath.Join(dir, "status.json")}
	slot := time.Now().Add(-5 * time.Hour)
	r.st.Slot, r.st.Pending = slot, []string{"db", "web"}
	alive := r.statusPath + ".alive"
	if err := os.WriteFile(alive, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(alive, old, old)
	r.resume(t.Context())
	if len(r.st.Pending) != 0 || r.st.VMs["web"].Result != "missed" || r.st.VMs["db"].Result != "missed" {
		t.Errorf("status after an hour without a helper: %+v", r.st)
	}
}

func TestHeartbeatRenewsAnEmptyFile(t *testing.T) {
	r := &runner{statusPath: filepath.Join(t.TempDir(), "status.json")}
	alive := r.statusPath + ".alive"
	os.WriteFile(alive, nil, 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(alive, old, old)
	defer r.heartbeat()()
	for range 100 {
		if info, err := os.Stat(alive); err == nil && time.Since(info.ModTime()) < time.Minute {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("the file kept its old time")
}

func TestUnreadableConfigIsNotNoSchedule(t *testing.T) {
	r := &runner{configPath: filepath.Join(t.TempDir(), "config.json")}
	if _, err := r.schedule(); err == nil {
		t.Errorf("a missing config.json reads as no schedule")
	}
	os.WriteFile(r.configPath, []byte(`{"disks_root":"/d"}`), 0o600)
	if s, err := r.schedule(); s != nil || err != nil {
		t.Errorf("no schedule: %v, %v", s, err)
	}
}

func TestUnreadKeepsOnlyVMsThatHadBackups(t *testing.T) {
	r := &runner{}
	r.st.VMs = map[string]docker.BackupRun{"web": {Result: "ok"}}
	gone := filepath.Join(t.TempDir(), "vm.json")
	web, other := VM{Name: "web"}, VM{Name: "other"}
	web.read(gone)
	other.read(gone)
	if got := r.unread([]VM{web, other}); len(got) != 1 || got[0].Name != "web" {
		t.Errorf("unread = %v, want web", got)
	}
}

func TestAnUnopenedSlotIsNotForgotten(t *testing.T) {
	const at = `{"time":"02:00","days":[0,1,2,3,4,5,6],"since":%q}`
	slot := time.Now().Add(-5 * time.Hour)
	for _, c := range []struct {
		name, config, want string
		alive              time.Time
	}{
		{"the helper was there a moment ago: the slot runs", fmt.Sprintf(`{"backup_schedule":`+at+`}`, slot.Add(-time.Hour).Format(time.RFC3339)), "failed", time.Now()},
		{"the host was down", fmt.Sprintf(`{"backup_schedule":`+at+`}`, slot.Add(-time.Hour).Format(time.RFC3339)), "missed", time.Now().Add(-time.Hour)},
		{"set again since", fmt.Sprintf(`{"backup_schedule":`+at+`}`, slot.Add(time.Hour).Format(time.RFC3339)), "ok", time.Now()},
		{"turned off since", `{}`, "ok", time.Now()},
	} {
		dir := t.TempDir()
		r := &runner{cli: newDeadDocker(t), statusPath: filepath.Join(dir, "status.json"), configPath: filepath.Join(dir, "config.json")}
		if err := os.WriteFile(r.configPath, []byte(c.config), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.statusPath+".alive", nil, 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(r.statusPath+".alive", c.alive, c.alive)
		r.st.Slot, r.st.Opening = slot, true
		r.st.VMs = map[string]docker.BackupRun{"web": {Result: "ok"}}
		r.resume(t.Context())
		if got := r.st.VMs["web"].Result; r.st.Opening || got != c.want {
			t.Errorf("%s: %q, opening %v; want %q", c.name, got, r.st.Opening, c.want)
		}
	}
}

func newDeadDocker(t *testing.T) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

func TestAVMTakenOutOfTheScheduleMissesNothing(t *testing.T) {
	r := &runner{cli: newDeadDocker(t), statusPath: filepath.Join(t.TempDir(), "status.json")}
	r.st.VMs = map[string]docker.BackupRun{"web": {Result: "ok"}, "db": {Result: "ok"}}
	r.keepIncluded([]VM{{Name: "web"}, {Name: "db", Unread: os.ErrNotExist}})
	r.markMissed(t.Context(), time.Now())
	if r.st.VMs["web"].Result != "ok" || r.st.VMs["db"].Result != "missed" {
		t.Errorf("status: %+v", r.st.VMs)
	}
}

func TestOnlyAMissingDiskIsWaitedFor(t *testing.T) {
	dir := t.TempDir()
	var gone, lost VM
	gone.read(filepath.Join(dir, "web", "vm.json"))
	if err := os.WriteFile(filepath.Join(dir, "db.qcow2"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lost.read(filepath.Join(dir, "vm.json"))
	if !gone.NotYet || lost.NotYet || lost.Unread == nil {
		t.Errorf("no folder: %+v; no vm.json in it: %+v", gone, lost)
	}
}

func TestAVMDockerDidNotDescribeIsWaitedFor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/containers/json") {
			w.Write([]byte(`[{"Id":"0123456789abcdef","Names":["/web"],"State":"exited","Mounts":[{"Type":"bind","Destination":"/lin_data"}]}]`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"message":"busy"}`))
	}))
	defer srv.Close()
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{cli: cli, hostRoot: t.TempDir()}
	vms, err := r.list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 1 || vms[0].Unread == nil || !vms[0].NotYet {
		t.Errorf("list = %+v, want web, unread for now", vms)
	}
}

func TestVMsAreListedOftenOnlyNearASlot(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name        string
		listed, due time.Time
		want        bool
	}{
		{"just listed, slot far away", now.Add(-tick), now.Add(time.Hour), false},
		{"listed long ago", now.Add(-grace - tick), now.Add(time.Hour), true},
		{"never listed, or every try failed", time.Time{}, now.Add(time.Hour), true},
		{"just listed, slot soon", now.Add(-tick), now.Add(nearSlot), true},
	} {
		if got := listNow(now, c.listed, c.due); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
