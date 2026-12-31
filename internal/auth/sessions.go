package auth

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const (
	SessionIdle   = time.Hour
	SessionMaxAge = 4 * time.Hour
)

type Session struct {
	User       string
	Stamp      string // the user's password hash at login: a changed password ends the session
	Created    time.Time
	LastActive time.Time
}

// Sessions lives in memory only: restarting the app logs everyone out.
type Sessions struct {
	mu sync.Mutex
	m  map[string]*Session
}

func NewSessions() *Sessions {
	return &Sessions{m: map[string]*Session{}}
}

func (s *Sessions) New(user, stamp string, now time.Time) string {
	b := make([]byte, 32)
	rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(now)
	s.m[token] = &Session{User: user, Stamp: stamp, Created: now, LastActive: now}
	return token
}

// Get returns the session's user if token is valid at now. active says
// whether this request counts as the user doing something; the dashboard's
// own periodic polling doesn't, or an open tab would never expire.
func (s *Sessions) Get(token string, now time.Time, active bool) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[token]
	if !ok {
		return Session{}, false
	}
	if now.Sub(sess.LastActive) > SessionIdle || now.Sub(sess.Created) > SessionMaxAge {
		delete(s.m, token)
		return Session{}, false
	}
	if active {
		sess.LastActive = now
	}
	return *sess, true
}

// Peek returns the session without checking its age or marking it as used.
func (s *Sessions) Peek(token string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.m[token]; ok {
		return *sess, true
	}
	return Session{}, false
}

func (s *Sessions) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, token)
}

func (s *Sessions) sweep(now time.Time) {
	for t, sess := range s.m {
		if now.Sub(sess.LastActive) > SessionIdle || now.Sub(sess.Created) > SessionMaxAge {
			delete(s.m, t)
		}
	}
}
