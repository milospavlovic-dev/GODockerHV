package auth

import (
	"sync"
	"time"
)

const (
	freeAttempts = 5
	maxLockout   = 5 * time.Minute
	// forgetAfter drops a key with no failure for this long; only swept
	// once the map holds sweepAbove keys, so a quiet server never forgets.
	forgetAfter = time.Hour
	sweepAbove  = 1000
)

// Throttle slows down password guessing: after freeAttempts failures for
// the same key (a user name, a client address) each further attempt must
// wait 1 s, 2 s, 4 s … up to maxLockout. A success clears the key.
type Throttle struct {
	mu   sync.Mutex
	m    map[string]*attempts
	free int
}

type attempts struct {
	failures int
	until    time.Time
	last     time.Time
	// prevUntil is until before the last failure, so Untry can put the
	// lockout back as it was and not leave one for an attempt never made.
	prevUntil time.Time
}

func NewThrottle() *Throttle {
	return NewThrottleAfter(freeAttempts)
}

// NewThrottleAfter is a Throttle that lets free failures through before
// it slows a key down.
func NewThrottleAfter(free int) *Throttle {
	return &Throttle{m: map[string]*attempts{}, free: free}
}

// Try is Wait and Fail in one step for every key: when none of them must
// wait, the attempt is counted as failed right away, before the slow
// password check, so a burst of parallel attempts can't all slip past
// the check before the first failure is recorded. Succeed takes it back.
func (t *Throttle) Try(keys []string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	var wait time.Duration
	for _, k := range keys {
		if a, ok := t.m[k]; ok && now.Before(a.until) {
			wait = max(wait, a.until.Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	for _, k := range keys {
		t.fail(k, now)
	}
	return 0
}

// Wait returns how long key must still wait before its next attempt.
func (t *Throttle) Wait(key string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, ok := t.m[key]
	if !ok || !now.Before(a.until) {
		return 0
	}
	return a.until.Sub(now)
}

// Untry takes back the attempt Try counted for keys, when the attempt was
// not made after all (another limit stopped it). Unlike Succeed it keeps
// the keys' earlier failures.
func (t *Throttle) Untry(keys []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		a, ok := t.m[k]
		if !ok {
			continue
		}
		a.failures--
		a.until = a.prevUntil
	}
}

func (t *Throttle) Fail(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.fail(key, now)
}

func (t *Throttle) fail(key string, now time.Time) {
	if len(t.m) >= sweepAbove {
		for k, x := range t.m {
			if now.Sub(x.last) > forgetAfter {
				delete(t.m, k)
			}
		}
	}
	a, ok := t.m[key]
	if !ok {
		a = &attempts{}
		t.m[key] = a
	}
	a.failures++
	a.last = now
	a.prevUntil = a.until
	if a.failures < t.free {
		return
	}
	d := time.Second << min(a.failures-t.free, 20)
	a.until = now.Add(min(d, maxLockout))
}

func (t *Throttle) Succeed(keys ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, k := range keys {
		delete(t.m, k)
	}
}
