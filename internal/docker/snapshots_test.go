package docker

import (
	"reflect"
	"testing"
)

// Captured from qemu-img 9.x `snapshot -l`.
const qemuImgSnapshotList = `Snapshot list:
ID      TAG               VM_SIZE                DATE        VM_CLOCK     ICOUNT
1       clean                 0 B 2026-12-03 10:18:45  0000:00:00.000          0
2       pre-update            0 B 2026-12-03 10:19:02  0000:00:00.000          0
`

func TestParseSnapshotListReturnsTags(t *testing.T) {
	got := parseSnapshotList(qemuImgSnapshotList)
	want := []string{"clean", "pre-update"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseSnapshotList() = %q, want %q", got, want)
	}
}

func TestParseSnapshotListWithNoSnapshotsIsEmptyNotNil(t *testing.T) {
	got := parseSnapshotList("")
	if got == nil || len(got) != 0 {
		t.Errorf("parseSnapshotList(\"\") = %#v, want empty non-nil slice (encodes as [] not null)", got)
	}
}
