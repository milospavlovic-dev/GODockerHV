package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDashboardComesUpOnceDockerDoes(t *testing.T) {
	up := false
	h := &whenDocker{start: func() (http.Handler, error) {
		if !up {
			return nil, errors.New("<no socket>")
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("dashboard")) }), nil
	}}
	get := func() string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		return rec.Body.String()
	}
	if page := get(); !strings.Contains(page, "Docker is not available") || !strings.Contains(page, "&lt;no socket&gt;") {
		t.Errorf("page without Docker: %s", page)
	}
	up = true
	if page := get(); page != "dashboard" {
		t.Errorf("page with Docker back: %s", page)
	}
}

func TestUnusedErrorPageEndsTheApp(t *testing.T) {
	h := &whenDocker{start: func() (http.Handler, error) { return nil, errors.New("no Docker") }}
	closed := make(chan bool, 1)
	go h.closeUnused(50*time.Millisecond, func() { closed <- true })
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the app stays with its page closed")
	}
}

func TestAlreadyRunsKnowsItsOwnPage(t *testing.T) {
	page := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(page)) }))
	defer srv.Close()
	for body, want := range map[string]bool{"<title>GODockerHV</title>": true, "<title>router</title>": false} {
		page = body
		if got := alreadyRuns(srv.URL); got != want {
			t.Errorf("%s: %v", body, got)
		}
	}
}
