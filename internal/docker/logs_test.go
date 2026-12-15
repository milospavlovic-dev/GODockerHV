package docker

import (
	"testing"
	"time"
)

func TestLocalTimesRewritesDockerTimestamps(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	in := "2026-12-04T21:15:01.847967553Z [INFO] Starting\n" +
		"2026-12-04T21:15:04.877394902Z \n" +
		"no timestamp here\n"
	want := "2026-12-04 22:15:01 [INFO] Starting\n" +
		"2026-12-04 22:15:04 \n" +
		"no timestamp here\n"
	if got := localTimes(in, loc); got != want {
		t.Errorf("localTimes:\n got %q\nwant %q", got, want)
	}
}

func TestLocalTimesEmptyLog(t *testing.T) {
	if got := localTimes("", time.UTC); got != "" {
		t.Errorf("empty log: got %q", got)
	}
}
