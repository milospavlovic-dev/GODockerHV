package docker

import (
	"testing"
	"time"
)

func TestStaleHelperSparesRunningAndRecent(t *testing.T) {
	now := time.Now()
	old := now.Add(-time.Hour)
	if staleHelper("running", old, now) {
		t.Errorf("a running helper must never be swept")
	}
	if staleHelper("exited", now.Add(-time.Minute), now) {
		t.Errorf("a helper stopped a minute ago may still be read by its caller")
	}
	for _, state := range []string{"created", "exited", "dead"} {
		if !staleHelper(state, old, now) {
			t.Errorf("an hour-old %s helper should be swept", state)
		}
	}
}
