package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dockerhv/internal/auth"
)

func TestRequireCSRFGuard(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	guarded := requireCSRFGuard(next)

	cases := []struct {
		name       string
		method     string
		path       string
		withHeader bool
		wantStatus int
	}{
		{"GET without header passes", http.MethodGet, "/api/vms", false, http.StatusOK},
		{"HEAD without header passes", http.MethodHead, "/api/vms", false, http.StatusOK},
		{"POST without header blocked", http.MethodPost, "/api/vms/foo/start", false, http.StatusForbidden},
		{"POST with header passes", http.MethodPost, "/api/vms/foo/start", true, http.StatusOK},
		{"DELETE without header blocked", http.MethodDelete, "/api/vms/foo", false, http.StatusForbidden},
		{"DELETE with header passes", http.MethodDelete, "/api/vms/foo", true, http.StatusOK},
		{"shutdown exempt without header", http.MethodPost, "/api/shutdown", false, http.StatusOK},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			if c.withHeader {
				req.Header.Set("X-Dockerhv-Request", "1")
			}
			rec := httptest.NewRecorder()
			guarded.ServeHTTP(rec, req)
			if rec.Code != c.wantStatus {
				t.Errorf("%s %s (header=%v) = %d, want %d", c.method, c.path, c.withHeader, rec.Code, c.wantStatus)
			}
		})
	}
}

func newAuthServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	usersPath := filepath.Join(dir, "users.json")
	users, err := auth.LoadUsers(usersPath)
	if err != nil {
		t.Fatalf("LoadUsers: %v", err)
	}
	if err := users.Add("admin1", auth.RoleAdmin, "admin-password"); err != nil {
		t.Fatalf("Add admin: %v", err)
	}
	if err := users.Add("op1", auth.RoleOperator, "operator-password"); err != nil {
		t.Fatalf("Add operator: %v", err)
	}
	s := New(nil, filepath.Join(dir, "vms"), filepath.Join(dir, "config.json"), dir, "test")
	s.EnableAuth(usersPath, auth.AuditPath(filepath.Join(dir, "config.json")))
	return s, usersPath
}

func login(t *testing.T, h http.Handler, user, password string) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"user":"`+user+`","password":"`+password+`"}`))
	req.Header.Set("X-Dockerhv-Request", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("login %s = %d %s", user, rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
				t.Errorf("session cookie lacks HttpOnly/Secure/SameSite=Strict: %+v", c)
			}
			return c
		}
	}
	t.Fatalf("login %s set no session cookie", user)
	return nil
}

func TestServiceModeEnforcesLoginAndRoles(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	do := func(method, path string, c *http.Cookie) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Dockerhv-Request", "1")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	if got := do(http.MethodGet, "/api/vms", nil); got != http.StatusUnauthorized {
		t.Errorf("GET /api/vms without login = %d, want 401", got)
	}
	if got := do(http.MethodGet, "/", nil); got != http.StatusSeeOther {
		t.Errorf("GET / without login = %d, want redirect to /login", got)
	}
	if got := do(http.MethodGet, "/login", nil); got != http.StatusOK {
		t.Errorf("GET /login = %d, want 200", got)
	}

	op := login(t, h, "op1", "operator-password")
	if got := do(http.MethodGet, "/api/session", op); got != http.StatusOK {
		t.Errorf("operator GET /api/session = %d, want 200", got)
	}
	for _, r := range []struct{ method, path string }{
		{http.MethodDelete, "/api/vms/X"},
		{http.MethodPost, "/api/vms"},
		{http.MethodPost, "/api/vms/X/modify"},
		{http.MethodGet, "/api/browse"},
		{http.MethodPost, "/api/nodes"},
		{http.MethodPost, "/api/image/build"},
		{http.MethodDelete, "/api/vms/X/snapshots/S"},
	} {
		if got := do(r.method, r.path, op); got != http.StatusForbidden {
			t.Errorf("operator %s %s = %d, want 403", r.method, r.path, got)
		}
	}

	if got := do(http.MethodPost, "/api/logout", op); got != http.StatusNoContent {
		t.Errorf("logout = %d", got)
	}
	if got := do(http.MethodGet, "/api/session", op); got != http.StatusUnauthorized {
		t.Errorf("session after logout = %d, want 401", got)
	}
}

func TestDeletedUserLosesOpenSession(t *testing.T) {
	s, usersPath := newAuthServer(t)
	h := s.Handler()
	op := login(t, h, "op1", "operator-password")

	users, err := auth.LoadUsers(usersPath)
	if err != nil {
		t.Fatalf("LoadUsers: %v", err)
	}
	if err := users.Delete("op1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// users.json's mtime may not move within the same clock tick; the
	// size change is what the cache sees.
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	req.AddCookie(op)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("deleted user's session = %d, want 401", rec.Code)
	}
}

func TestChangedPasswordEndsOpenSession(t *testing.T) {
	s, usersPath := newAuthServer(t)
	h := s.Handler()
	op := login(t, h, "op1", "operator-password")
	admin := login(t, h, "admin1", "admin-password")

	users, err := auth.LoadUsers(usersPath)
	if err != nil {
		t.Fatalf("LoadUsers: %v", err)
	}
	if err := users.SetPassword("op1", "new-operator-password"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	for _, c := range []struct {
		cookie *http.Cookie
		want   int
	}{{op, http.StatusUnauthorized}, {admin, http.StatusOK}} {
		req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
		req.AddCookie(c.cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("session after op1's password change = %d, want %d", rec.Code, c.want)
		}
	}
	login(t, h, "op1", "new-operator-password")
}

func TestOnlyLoginAndStaticArePublic(t *testing.T) {
	s, _ := newAuthServer(t)
	public := map[string]bool{"/static/": true, "GET /login": true, "POST /api/login": true}
	for pattern, role := range s.routes {
		if (role == rolePublic) != public[pattern] {
			t.Errorf("route %q has role %q", pattern, role)
		}
	}
}

func TestDesktopModeNeedsNoLogin(t *testing.T) {
	s := New(nil, t.TempDir(), filepath.Join(t.TempDir(), "config.json"), "", "test")
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"auth":false`) {
		t.Errorf("desktop /api/session = %d %s", rec.Code, rec.Body.String())
	}
}

func TestConsoleRefusesCrossOriginWebSocket(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	op := login(t, h, "op1", "operator-password")
	req := httptest.NewRequest(http.MethodGet, "https://hv.example:7070/vm/X/console/websockify", nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(op)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin console WebSocket = %d, want 403", rec.Code)
	}
}

func TestServiceModeAuditsChangesAndKeepsBodySecretsOut(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	do := func(method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Dockerhv-Request", "1")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	failed := do(http.MethodPost, "/api/login", `{"user":"admin1","password":"nope-nope"}`, nil)
	if failed.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password login = %d", failed.Code)
	}
	op := login(t, h, "op1", "operator-password")
	do(http.MethodDelete, "/api/vms/X", "", op)
	admin := login(t, h, "admin1", "admin-password")
	rec := do(http.MethodPost, "/api/autostart", `{"node":"nope","password":"secret-in-body"}`, admin)
	if rec.Code == http.StatusBadRequest {
		t.Errorf("handler did not get the body back after the audit peek: %s", rec.Body.String())
	}
	do(http.MethodPost, "/api/logout", "", admin)

	entries, err := s.auth.audit.Recent(100)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%s %s %s ok=%v", e.User, e.Action, e.Target, e.OK))
	}
	want := []string{
		"admin1 Log out  ok=true",
		"admin1 Save autostart order  ok=false",
		"admin1 Log in  ok=true",
		"op1 Delete VM X ok=false",
		"op1 Log in  ok=true",
		"admin1 Log in  ok=false",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("audit entries:\n got %q\nwant %q", got, want)
	}
	data, err := os.ReadFile(auth.AuditPath(s.configPath))
	if err != nil {
		t.Fatalf("reading audit.log: %v", err)
	}
	if strings.Contains(string(data), "secret-in-body") || strings.Contains(string(data), "admin-password") {
		t.Errorf("audit.log contains a secret: %s", data)
	}
}

// Desktop mode has no login; a page that re-points its own name at
// 127.0.0.1 (DNS rebinding) still sends that name as Host.
func TestLocalOnlyRefusesNonLoopbackHost(t *testing.T) {
	h := LocalOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for host, want := range map[string]int{
		"127.0.0.1:7070":      http.StatusOK,
		"localhost:7070":      http.StatusOK,
		"[::1]:7070":          http.StatusOK,
		"127.0.0.1":           http.StatusOK,
		"evil.example:7070":   http.StatusForbidden,
		"192.168.1.7:7070":  http.StatusForbidden,
		"localhost.evil:7070": http.StatusForbidden,
		"":                    http.StatusForbidden,
	} {
		req := httptest.NewRequest("POST", "/api/vms/X/start", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Host %q: got %d, want %d", host, rec.Code, want)
		}
	}
}

func TestJournalLineCannotBeSplit(t *testing.T) {
	if got := noControlChars("admin\nFAKE line\r\x1b[2J\u2028x\u2029"); strings.ContainsAny(got, "\n\r\x1b\u2028\u2029") {
		t.Errorf("control characters left in %q", got)
	}
}

func TestLoginRefusesOversizedBody(t *testing.T) {
	s := &Server{}
	dir := t.TempDir()
	s.EnableAuth(filepath.Join(dir, "users.json"), filepath.Join(dir, "audit.log"))
	body := `{"user":"ana","password":"` + strings.Repeat("x", 10000) + `"}`
	rec := httptest.NewRecorder()
	s.handleLogin(rec, httptest.NewRequest("POST", "/api/login", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a 10 KB login body got %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestReloadInSameSecondAsBeaconKeepsServer(t *testing.T) {
	s := &Server{mux: http.NewServeMux()}
	s.handleShutdown(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/shutdown", nil))
	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	time.Sleep(shutdownGracePeriod + 300*time.Millisecond)
	if s.lastSeen.Load() == 0 {
		t.Errorf("a request right after the close beacon did not count as a reload")
	}
}

func loginFrom(h http.Handler, addr, user, password string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"user":"`+user+`","password":"`+password+`"}`))
	req.Header.Set("X-Dockerhv-Request", "1")
	req.RemoteAddr = addr
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestFailedLoginsFromElsewhereDoNotLockOutAKnownAdmin(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	if code := loginFrom(h, "10.0.0.5:4000", "admin1", "admin-password"); code != http.StatusNoContent {
		t.Fatalf("first login = %d", code)
	}
	slowed := 0
	for i := range 30 {
		if loginFrom(h, fmt.Sprintf("10.9.0.%d:5000", i), "admin1", "guess") == http.StatusTooManyRequests {
			slowed++
		}
	}
	if slowed == 0 {
		t.Errorf("guessing one name from 30 addresses was never slowed down")
	}
	if code := loginFrom(h, "10.0.0.5:4001", "admin1", "admin-password"); code != http.StatusNoContent {
		t.Errorf("the admin, from where they logged in before, got %d after failed logins from other addresses", code)
	}
}

func TestLoginsThatFailOnAnUnreadableUserFileAreNotCountedAsGuesses(t *testing.T) {
	s, usersPath := newAuthServer(t)
	h := s.Handler()
	good, err := os.ReadFile(usersPath)
	if err != nil {
		t.Fatalf("reading users.json: %v", err)
	}
	if err := os.WriteFile(usersPath, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("breaking users.json: %v", err)
	}
	for i := range 30 {
		if code := loginFrom(h, fmt.Sprintf("10.9.0.%d:5000", i), "admin1", "admin-password"); code != http.StatusInternalServerError {
			t.Fatalf("login with an unreadable users.json = %d, want 500", code)
		}
	}
	if err := os.WriteFile(usersPath, good, 0o600); err != nil {
		t.Fatalf("restoring users.json: %v", err)
	}
	if code := loginFrom(h, "10.8.0.1:5000", "admin1", "admin-password"); code != http.StatusNoContent {
		t.Errorf("after users.json is readable again the admin's login = %d, want 204", code)
	}
}
