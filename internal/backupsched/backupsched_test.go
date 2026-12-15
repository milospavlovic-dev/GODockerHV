package backupsched

import (
	"fmt"
	"testing"
	"time"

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
