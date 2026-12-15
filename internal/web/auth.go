package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"dockerhv/internal/auth"
)

const (
	sessionCookie = "dockerhv_session"
	// rolePublic marks a route reachable without logging in.
	rolePublic auth.Role = ""
)

// authState is service mode's login layer; nil on Server means desktop
// mode, where every route is open (127.0.0.1 only).
type authState struct {
	users    *userCache
	sessions *auth.Sessions
	throttle *auth.Throttle
	// userThrottle counts a name's failures from every address, against
	// guessing spread over many addresses. It lets more through than
	// throttle and does not apply where that user has logged in before
	// (knownLogins), so failures from elsewhere can't lock a user out of
	// the places they work from.
	userThrottle *auth.Throttle
	knownMu      sync.Mutex
	knownLogins  map[string]bool // user + "\x00" + address
	audit        *auth.AuditLog
}

func (a *authState) knownLogin(user, ip string) bool {
	a.knownMu.Lock()
	defer a.knownMu.Unlock()
	return a.knownLogins[user+"\x00"+ip]
}

func (a *authState) rememberLogin(user, ip string) {
	a.knownMu.Lock()
	defer a.knownMu.Unlock()
	if len(a.knownLogins) >= 10000 {
		clear(a.knownLogins)
	}
	a.knownLogins[user+"\x00"+ip] = true
}

// userCache re-reads users.json when it changes, so `dockerhv user` run
// while the service is up takes effect without a restart — including a
// deleted user or changed role cutting off sessions already open.
type userCache struct {
	path  string
	mu    sync.Mutex
	mod   time.Time
	size  int64
	users *auth.Users
}

func (c *userCache) get() (*auth.Users, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, err := os.Stat(c.path)
	if err != nil {
		return nil, err
	}
	if c.users == nil || !st.ModTime().Equal(c.mod) || st.Size() != c.size {
		u, err := auth.LoadUsers(c.path)
		if err != nil {
			return nil, err
		}
		c.users, c.mod, c.size = u, st.ModTime(), st.Size()
	}
	return c.users, nil
}

// invalidate makes the next get re-read users.json: a password change
// keeps the file's size and may keep its mtime on a coarse filesystem.
func (c *userCache) invalidate() {
	c.mu.Lock()
	c.users = nil
	c.mu.Unlock()
}

func (c *userCache) user(name string) (auth.User, bool) {
	u, err := c.get()
	if err != nil {
		return auth.User{}, false
	}
	for _, x := range u.List() {
		if x.Name == name {
			return x, true
		}
	}
	return auth.User{}, false
}

// EnableAuth turns on service mode's login: every route then needs the
// role it was registered with (see route).
func (s *Server) EnableAuth(usersPath, auditPath string) {
	s.auth = &authState{
		users:        &userCache{path: usersPath},
		sessions:     auth.NewSessions(),
		throttle:     auth.NewThrottle(),
		userThrottle: auth.NewThrottleAfter(20),
		knownLogins:  map[string]bool{},
		audit:        auth.NewAuditLog(auditPath),
	}
}

type ctxKey int

const userKey ctxKey = 0

// route registers h behind the minimum role need. Every route goes through
// here, so none can be added without deciding who may call it.
func (s *Server) route(pattern string, need auth.Role, h http.HandlerFunc) {
	s.routes[pattern] = need
	s.mux.Handle(pattern, s.require(need, h))
}

func (s *Server) require(need auth.Role, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil || need == rolePublic {
			h(w, r)
			return
		}
		user, role, ok := s.sessionUser(r)
		if !ok {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.Error(w, "login required", http.StatusUnauthorized)
			} else {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			}
			return
		}
		if !role.Allows(need) {
			msg := fmt.Sprintf("%s may not do this (needs %s)", user, need)
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				s.recordAudit(auth.AuditEntry{Time: time.Now(), User: user, IP: clientIP(r), Action: auditAction(r), Target: r.PathValue("name"), Error: msg})
			}
			http.Error(w, msg, http.StatusForbidden)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), userKey, user))
		if (r.Method != http.MethodGet && r.Method != http.MethodHead && r.URL.Path != "/api/shutdown" && r.URL.Path != "/api/logout") || auditedReads[r.Pattern] {
			s.audited(w, r, user, h)
			return
		}
		h(w, r)
	})
}

// sessionUser resolves the request's session cookie to a user that still
// exists in users.json with the same password, with the role it has there
// now.
func (s *Server) sessionUser(r *http.Request) (string, auth.Role, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", "", false
	}
	active := r.Header.Get("X-Dockerhv-Poll") == ""
	sess, ok := s.auth.sessions.Get(c.Value, time.Now(), active)
	if !ok {
		return "", "", false
	}
	u, ok := s.auth.users.user(sess.User)
	if !ok || u.Hash != sess.Stamp {
		s.auth.sessions.Delete(c.Value)
		return "", "", false
	}
	return u.Name, u.Role, true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	data, err := staticFS.ReadFile("static/login.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(data)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		http.Error(w, "login is only used in service mode", http.StatusNotFound)
		return
	}
	var body struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	// Reachable without a login: a name and a password never need more,
	// and an unbounded body would let anyone fill the server's memory.
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	now := time.Now()
	ip := clientIP(r)
	// A name no user can have gets no throttle entry of its own: the
	// address's entry still counts it. A valid name is throttled per
	// address it is tried from, and across addresses by userThrottle.
	validName := auth.ValidateUserName(body.User) == nil
	keys := []string{"ip:" + ip}
	if validName {
		keys = append(keys, "user:"+body.User+"\x00"+ip)
	}
	globalKey := "user:" + body.User
	useGlobal := validName && !s.auth.knownLogin(body.User, ip)
	wait := s.auth.throttle.Try(keys, now)
	if wait == 0 && useGlobal {
		if wait = s.auth.userThrottle.Try([]string{globalKey}, now); wait > 0 {
			s.auth.throttle.Untry(keys) // not tried after all
		}
	}
	if wait > 0 {
		http.Error(w, fmt.Sprintf("too many failed attempts, try again in %d s", int(wait.Seconds())+1), http.StatusTooManyRequests)
		return
	}
	users, err := s.auth.users.get()
	if err != nil {
		// Nothing was checked, so it is no failed guess.
		s.auth.throttle.Untry(keys)
		if useGlobal {
			s.auth.userThrottle.Untry([]string{globalKey})
		}
		log.Printf("login: reading users: %v", err)
		http.Error(w, "login is unavailable right now, see the server's log", http.StatusInternalServerError)
		return
	}
	u, ok := users.Verify(body.User, body.Password)
	if !ok {
		if validName && !useGlobal {
			// From an address this user logged in from: not checked
			// against the limit across addresses, but it still counts.
			s.auth.userThrottle.Fail(globalKey, now)
		}
		s.recordAudit(auth.AuditEntry{Time: now, User: auditName(body.User), IP: ip, Action: "Log in", Error: "wrong user name or password"})
		http.Error(w, "wrong user name or password", http.StatusUnauthorized)
		return
	}
	s.auth.throttle.Succeed(keys...)
	s.auth.userThrottle.Succeed(globalKey)
	s.auth.rememberLogin(body.User, ip)
	s.startSession(w, u.Name, u.Hash, now)
	s.recordAudit(auth.AuditEntry{Time: now, User: u.Name, IP: ip, Action: "Log in", OK: true})
	w.WriteHeader(http.StatusNoContent)
}

// auditName is what a failed login records as the user: anyone can type
// it without logging in, so a name no user can have is not kept as typed.
func auditName(name string) string {
	if auth.ValidateUserName(name) != nil {
		return "(invalid user name)"
	}
	return name
}

func (s *Server) startSession(w http.ResponseWriter, user, stamp string, now time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    s.auth.sessions.New(user, stamp, now),
		Path:     "/",
		MaxAge:   int(auth.SessionMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		if c, err := r.Cookie(sessionCookie); err == nil {
			s.auth.sessions.Delete(c.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
		if user, ok := r.Context().Value(userKey).(string); ok {
			s.recordAudit(auth.AuditEntry{Time: time.Now(), User: user, IP: clientIP(r), Action: "Log out", OK: true})
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSession tells the dashboard whether it runs behind a login and,
// if so, who is logged in — it hides what the role can't use.
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{"auth": s.auth != nil}
	if s.auth != nil {
		if user, role, ok := s.sessionUser(r); ok {
			resp["user"], resp["role"] = user, role
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}
