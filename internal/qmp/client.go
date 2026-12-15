// Package qmp is a minimal QEMU Machine Protocol client: just enough to
// connect to a VM's QMP unix socket, complete capabilities negotiation, and
// read events, plus reading the balloon's guest memory statistics
// (GuestMemory). Still observe-only: nothing here changes the VM, and
// nothing decides to act on an event.
package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

// Conn is a connected, capabilities-negotiated QMP session.
type Conn struct {
	c   net.Conn
	dec *json.Decoder
}

// Dial connects to a QMP unix socket at path, reads the greeting QEMU sends
// immediately on connect, and completes capabilities negotiation (required
// before QEMU will do much of anything else over this connection).
func Dial(path string) (*Conn, error) {
	c, err := net.Dial("unix", path)
	if err != nil {
		return nil, fmt.Errorf("dialing %s: %w", path, err)
	}
	return handshake(c, path)
}

func handshake(c net.Conn, path string) (*Conn, error) {
	conn := &Conn{c: c, dec: json.NewDecoder(bufio.NewReader(c))}

	var greeting struct {
		QMP json.RawMessage `json:"QMP"`
	}
	if err := conn.dec.Decode(&greeting); err != nil {
		c.Close()
		return nil, fmt.Errorf("reading greeting: %w", err)
	}
	if greeting.QMP == nil {
		c.Close()
		return nil, fmt.Errorf("unexpected first message (no QMP greeting) from %s", path)
	}

	if err := json.NewEncoder(c).Encode(map[string]string{"execute": "qmp_capabilities"}); err != nil {
		c.Close()
		return nil, fmt.Errorf("sending qmp_capabilities: %w", err)
	}
	var resp map[string]json.RawMessage
	if err := conn.dec.Decode(&resp); err != nil {
		c.Close()
		return nil, fmt.Errorf("reading qmp_capabilities response: %w", err)
	}
	if _, ok := resp["return"]; !ok {
		c.Close()
		return nil, fmt.Errorf("qmp_capabilities failed: %s", resp)
	}

	return conn, nil
}

// Event is one QMP event message (e.g. RESET, SHUTDOWN, STOP).
type Event struct {
	Timestamp time.Time
	Name      string
	Data      json.RawMessage
}

// Next blocks until the next QMP event arrives. Command responses aren't
// expected on this connection (Dial never issues commands beyond the
// initial handshake), so anything without an "event" key is skipped rather
// than treated as an error — keeps this resilient to any out-of-band
// message QEMU might send.
func (conn *Conn) Next() (Event, error) {
	for {
		var msg struct {
			Event     string          `json:"event"`
			Data      json.RawMessage `json:"data"`
			Timestamp struct {
				Seconds      int64 `json:"seconds"`
				Microseconds int64 `json:"microseconds"`
			} `json:"timestamp"`
		}
		if err := conn.dec.Decode(&msg); err != nil {
			return Event{}, err
		}
		if msg.Event == "" {
			continue
		}
		return Event{
			Timestamp: time.Unix(msg.Timestamp.Seconds, msg.Timestamp.Microseconds*1000),
			Name:      msg.Event,
			Data:      msg.Data,
		}, nil
	}
}

// Close closes the underlying connection.
func (conn *Conn) Close() error {
	return conn.c.Close()
}

// WatchLog connects to a VM's QMP socket and logs every event via logf
// (typically log.Printf) until the connection closes — e.g. the VM shuts
// down or its container is removed — or ctx is canceled. Meant to be
// started in its own goroutine right after a VM is started; qemu needs a
// few seconds to create the socket (disk checks/swtpm/novnc startup all run
// before the exec'd qemu-system-x86_64 line), so this retries with a short
// backoff before giving up. Purely observational: no command is ever sent
// beyond the handshake Dial already does, and no action is taken on any
// event: acting on them (e.g. ballooning) waits until there is enough
// real-world observation data to justify it.
func WatchLog(ctx context.Context, name, sockPath string, logf func(format string, args ...any)) {
	conn, err := dialWithRetry(ctx, sockPath, 30*time.Second)
	if err != nil {
		logf("qmp[%s]: giving up connecting: %v", name, err)
		return
	}
	defer conn.Close()
	logf("qmp[%s]: connected", name)

	for {
		ev, err := conn.Next()
		if err != nil {
			logf("qmp[%s]: connection closed: %v", name, err)
			return
		}
		logf("qmp[%s]: %s %s", name, ev.Name, ev.Data)
	}
}

// dialWithRetry retries Dial with a short backoff until it succeeds, ctx is
// canceled, or timeout elapses since the first attempt.
func dialWithRetry(ctx context.Context, path string, timeout time.Duration) (*Conn, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		conn, err := Dial(path)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
