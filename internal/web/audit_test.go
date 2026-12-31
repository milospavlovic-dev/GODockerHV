package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuditSaysWhichBackupAndWhichAddress(t *testing.T) {
	s, _ := newAuthServer(t)
	mux := http.NewServeMux()
	for _, pattern := range []string{"DELETE /api/restore", "POST /api/restore", "PUT /api/shared-addresses/{ip}", "DELETE /api/shared-addresses/{ip}"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			s.audited(w, r, "admin1", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		})
	}
	for _, c := range []struct{ method, url, body, action, target, detail string }{
		{"DELETE", "/api/restore?node=n1&dir=/backups&path=hostA&backup=web-1", "", "Delete backup", "", "backup web-1 in /backups/hostA"},
		{"POST", "/api/restore", `{"as":"web2","dir":"/backups","path":".","backup":"web-1"}`, "Restore to host", "web2", "backup web-1 in /backups"},
		{"PUT", "/api/shared-addresses/192.0.2.9", `{"name":"sql","vms":["a"]}`, "Set shared address", "192.0.2.9", "name sql"},
		{"DELETE", "/api/shared-addresses/192.0.2.9", "", "Remove shared address", "192.0.2.9", ""},
	} {
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c.method, c.url, strings.NewReader(c.body)))
		got, err := s.auth.audit.Recent(1)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s %s: %v, %v", c.method, c.url, got, err)
		}
		if e := got[0]; e.Action != c.action || e.Target != c.target || e.Detail != c.detail {
			t.Errorf("%s %s: %q %q %q", c.method, c.url, e.Action, e.Target, e.Detail)
		}
	}
}
