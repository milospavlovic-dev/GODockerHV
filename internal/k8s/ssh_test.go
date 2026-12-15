package k8s

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// noDeadlineConn is a connection like an SSH channel or an `ssh -W` pipe:
// SetDeadline does nothing.
type noDeadlineConn struct{ net.Conn }

func (noDeadlineConn) SetDeadline(time.Time) error { return errors.New("deadline not supported") }

func TestRunGivesUpWhenTheContextEndsOnAConnWithoutDeadlines(t *testing.T) {
	c := testCluster(t)
	n := c.Nodes[0]
	n.HostKeyPub = c.SSHPub
	ours, theirs := net.Pipe()
	defer theirs.Close()
	go io.Copy(io.Discard, theirs) // a node that never answers
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, noDeadlineConn{ours}, c, n, "true")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Run returned %v, want the deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Run still hangs 5 s after its context ended")
	}
}
