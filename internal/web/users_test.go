package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dockerhv/internal/auth"
)

func call(h http.Handler, method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	req.Header.Set("X-Dockerhv-Request", "1")
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestOperatorCannotManageUsers(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	op := login(t, h, "op1", "operator-password")
	if got := call(h, "GET", "/api/users", "", op).Code; got != http.StatusForbidden {
		t.Errorf("operator GET /api/users = %d, want 403", got)
	}
	if got := call(h, "POST", "/api/users", `{"name":"x","role":"admin","password":"password1","admin_password":"operator-password"}`, op).Code; got != http.StatusForbidden {
		t.Errorf("operator POST /api/users = %d, want 403", got)
	}
}

func TestAdminUserChangesNeedTheirOwnPassword(t *testing.T) {
	s, usersPath := newAuthServer(t)
	h := s.Handler()
	admin := login(t, h, "admin1", "admin-password")

	rec := call(h, "POST", "/api/users", `{"name":"ana","role":"operator","password":"ana-password","admin_password":"wrong-one"}`, admin)
	if rec.Code != http.StatusForbidden {
		t.Errorf("add with a wrong admin password = %d, want 403", rec.Code)
	}
	rec = call(h, "POST", "/api/users", `{"name":"ana","role":"operator","password":"ana-password","admin_password":"admin-password"}`, admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add ana = %d %s", rec.Code, rec.Body.String())
	}
	ana := login(t, h, "ana", "ana-password")

	rec = call(h, "POST", "/api/users/ana/role", `{"role":"admin","admin_password":"admin-password"}`, admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("promote ana = %d %s", rec.Code, rec.Body.String())
	}
	if got := call(h, "GET", "/api/users", "", ana).Code; got != http.StatusOK {
		t.Errorf("ana's open session after promotion: GET /api/users = %d, want 200", got)
	}

	rec = call(h, "POST", "/api/users/ana/password", `{"password":"ana-new-password","admin_password":"admin-password"}`, admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reset ana = %d %s", rec.Code, rec.Body.String())
	}
	if got := call(h, "GET", "/api/session", "", ana).Code; got != http.StatusUnauthorized {
		t.Errorf("ana's session after a reset = %d, want 401", got)
	}

	rec = call(h, "DELETE", "/api/users/ana", `{"admin_password":"admin-password"}`, admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete ana = %d %s", rec.Code, rec.Body.String())
	}
	users, _ := auth.LoadUsers(usersPath)
	if len(users.List()) != 2 {
		t.Errorf("users after delete = %+v", users.List())
	}
	audit, err := os.ReadFile(auth.AuditPath(filepath.Join(filepath.Dir(usersPath), "config.json")))
	if err != nil {
		t.Fatalf("reading audit log: %v", err)
	}
	if !strings.Contains(string(audit), "Reset user password") || strings.Contains(string(audit), "ana-password") {
		t.Errorf("audit log lacks the reset or holds a password:\n%s", audit)
	}
}

func TestAdminCannotDemoteOrDeleteThemselves(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	admin := login(t, h, "admin1", "admin-password")
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/users/admin1/role", `{"role":"operator","admin_password":"admin-password"}`},
		{"POST", "/api/users/admin1/password", `{"password":"another-password","admin_password":"admin-password"}`},
		{"DELETE", "/api/users/admin1", `{"admin_password":"admin-password"}`},
	} {
		if got := call(h, c.method, c.path, c.body, admin).Code; got != http.StatusBadRequest {
			t.Errorf("%s %s on yourself = %d, want 400", c.method, c.path, got)
		}
	}
}

func TestChangeOwnPasswordKeepsThisTabAndEndsOthers(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	tab1 := login(t, h, "op1", "operator-password")
	tab2 := login(t, h, "op1", "operator-password")

	if got := call(h, "POST", "/api/me/password", `{"old_password":"wrong-one","password":"new-operator-password"}`, tab1).Code; got != http.StatusForbidden {
		t.Errorf("change with a wrong old password = %d, want 403", got)
	}
	rec := call(h, "POST", "/api/me/password", `{"old_password":"operator-password","password":"new-operator-password"}`, tab1)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("change own password = %d %s", rec.Code, rec.Body.String())
	}
	var fresh *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			fresh = c
		}
	}
	if fresh == nil {
		t.Fatalf("no new session cookie after a password change")
	}
	if got := call(h, "GET", "/api/session", "", fresh).Code; got != http.StatusOK {
		t.Errorf("this tab's new session = %d, want 200", got)
	}
	for name, c := range map[string]*http.Cookie{"old cookie of this tab": tab1, "other tab": tab2} {
		if got := call(h, "GET", "/api/vms", "", c).Code; got != http.StatusUnauthorized {
			t.Errorf("%s after a password change = %d, want 401", name, got)
		}
	}
	login(t, h, "op1", "new-operator-password")
}

func TestOpenConsoleEndsWithItsUsersSession(t *testing.T) {
	s, _ := newAuthServer(t)
	h := s.Handler()
	now := time.Now()
	open := func() (string, auth.Session) {
		token := login(t, h, "op1", "operator-password").Value
		sess, _ := s.auth.sessions.Peek(token)
		return token, sess
	}

	token, sess := open()
	if !s.consoleAllowed(token, &sess, now) {
		t.Errorf("a fresh session's console was closed")
	}
	s.auth.sessions.Get(token, now.Add(auth.SessionIdle+time.Minute), false) // the dashboard's poll ends it
	if !s.consoleAllowed(token, &sess, now.Add(auth.SessionIdle+time.Minute)) {
		t.Errorf("closed for no clicks in the dashboard")
	}
	if s.consoleAllowed(token, &sess, now.Add(auth.SessionMaxAge+time.Minute)) {
		t.Errorf("open past the longest session")
	}

	token, sess = open()
	s.auth.sessions.Delete(token)
	if s.consoleAllowed(token, &sess, now) {
		t.Errorf("open after a logout")
	}

	token, sess = open()
	admin := login(t, h, "admin1", "admin-password")
	if rec := call(h, "DELETE", "/api/users/op1", `{"admin_password":"admin-password"}`, admin); rec.Code != http.StatusNoContent {
		t.Fatalf("delete op1 = %d %s", rec.Code, rec.Body.String())
	}
	if s.consoleAllowed(token, &sess, now) {
		t.Errorf("open after its user was deleted")
	}
}

func TestNoOtherSiteMayFrameTheDashboard(t *testing.T) {
	s, _ := newAuthServer(t)
	if got := call(s.Handler(), "GET", "/login", "", nil).Header().Get("Content-Security-Policy"); got != "frame-ancestors 'self'" {
		t.Errorf("Content-Security-Policy = %q", got)
	}
}
