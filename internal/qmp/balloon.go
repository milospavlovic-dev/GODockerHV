package qmp

import (
	"encoding/json"
	"math"
	"net"
	"time"
)

// statsStale is how old the guest's last balloon report may be: the
// templates ask for one every 5 s, so anything older means the guest's
// driver or service has stopped reporting.
const statsStale = 30 * time.Second

// GuestMemory reads the guest's own view of its memory from the
// virtio-balloon device's statistics, over the VM's stats-only QMP socket
// (the event socket is held by WatchLog). Only qom-get is sent: this reads,
// it never inflates the balloon. ok is false when the guest has no balloon
// driver reporting (Windows without virtio-win's Balloon service, a VM made
// before the device was in the template, or one still booting).
func GuestMemory(path string, timeout time.Duration) (totalMB, usedMB uint64, ok bool) {
	conn, err := Dial(path)
	if err != nil {
		return 0, 0, false
	}
	defer conn.Close()
	conn.c.SetDeadline(time.Now().Add(timeout))
	return conn.guestMemory()
}

// GuestMemoryOver is GuestMemory over an already open connection to the
// stats socket, e.g. one carried over SSH from a remote host. It closes c.
func GuestMemoryOver(c net.Conn, timeout time.Duration) (totalMB, usedMB uint64, ok bool) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	conn, err := handshake(c, "stats socket")
	if err != nil {
		return 0, 0, false
	}
	return conn.guestMemory()
}

func (conn *Conn) guestMemory() (totalMB, usedMB uint64, ok bool) {

	cmd := map[string]any{
		"execute":   "qom-get",
		"arguments": map[string]string{"path": "/machine/peripheral/balloon0", "property": "guest-stats"},
	}
	if err := json.NewEncoder(conn.c).Encode(cmd); err != nil {
		return 0, 0, false
	}
	for {
		var msg map[string]json.RawMessage
		if err := conn.dec.Decode(&msg); err != nil {
			return 0, 0, false
		}
		if _, isEvent := msg["event"]; isEvent {
			continue
		}
		ret, found := msg["return"]
		if !found {
			return 0, 0, false
		}
		return parseGuestStats(ret, time.Now())
	}
}

func parseGuestStats(raw json.RawMessage, now time.Time) (totalMB, usedMB uint64, ok bool) {
	var r struct {
		Stats      map[string]uint64 `json:"stats"`
		LastUpdate int64             `json:"last-update"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0, 0, false
	}
	if r.LastUpdate == 0 || now.Sub(time.Unix(r.LastUpdate, 0)) > statsStale {
		return 0, 0, false
	}
	known := func(k string) (uint64, bool) {
		v, has := r.Stats[k]
		return v, has && v != math.MaxUint64
	}
	total, hasTotal := known("stat-total-memory")
	// "Available" counts reclaimable cache as free, like the guest's own
	// task manager; older drivers only report "free".
	avail, hasAvail := known("stat-available-memory")
	if !hasAvail {
		avail, hasAvail = known("stat-free-memory")
	}
	if !hasTotal || !hasAvail || total == 0 || avail > total {
		return 0, 0, false
	}
	return total >> 20, (total - avail) >> 20, true
}
