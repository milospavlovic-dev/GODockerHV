package docker

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLockOfAGoneProcessIsDead(t *testing.T) {
	now := time.Now()
	self := strings.TrimPrefix(procHolder(), "proc:")
	if !procHolderAlive(self, now, now) {
		t.Fatalf("this process's own lock counts as dead: %s", self)
	}

	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting a process: %v", err)
	}
	pid := cmd.Process.Pid
	gone := fmt.Sprintf("%s:%s:%d:%s", machineID(), bootID(), pid, procStart(pid))
	cmd.Wait()
	if procHolderAlive(gone, now, now) {
		t.Errorf("a lock of an exited process counts as alive")
	}

	f := strings.Split(self, ":")
	if procHolderAlive(strings.Join([]string{f[0], "another-boot", f[2], f[3]}, ":"), now, now) {
		t.Errorf("a lock from before a reboot counts as alive")
	}
	if procHolderAlive(strings.Join([]string{f[0], f[1], f[2], "1"}, ":"), now, now) {
		t.Errorf("a lock of a reused PID counts as alive")
	}
	if procHolderAlive("", now, now) {
		t.Errorf("a lock without a holder counts as alive")
	}

	other := "another-machine:b:1:1"
	if !procHolderAlive(other, now.Add(-time.Minute), now) {
		t.Errorf("another machine's fresh lock counts as dead")
	}
	if procHolderAlive(other, now.Add(-foreignGrace-time.Minute), now) {
		t.Errorf("another machine's lock outlived foreignGrace")
	}
}
