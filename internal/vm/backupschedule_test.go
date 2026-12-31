package vm

import (
	"path/filepath"
	"testing"
)

func TestSavingTheSameScheduleKeepsItsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	set := func(at string) BackupSchedule {
		t.Helper()
		if err := SetBackupSchedule(path, "", "", &BackupSchedule{Time: at, Days: []int{1, 2}}); err != nil {
			t.Fatal(err)
		}
		var cfg Config
		if err := readStrict(path, &cfg); err != nil {
			t.Fatal(err)
		}
		return *cfg.BackupSchedule
	}
	first := set("02:00")
	if again := set("02:00"); !again.Since.Equal(first.Since) {
		t.Errorf("the same schedule starts anew: %v, was %v", again.Since, first.Since)
	}
	if other := set("23:00"); !other.Since.After(first.Since) || other.Time != "23:00" {
		t.Errorf("a new time: %+v", other)
	}
}
