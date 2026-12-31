package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// whenDocker serves the dashboard, or, while Docker doesn't answer, a page
// that says so and reloads itself: the dashboard comes up in its place as
// soon as Docker does.
type whenDocker struct {
	start    func() (http.Handler, error) // the dashboard; called until it works
	mu       sync.Mutex
	ready    http.Handler
	lastSeen atomic.Int64 // UnixNano of the last request
}

func (h *whenDocker) dashboard() (http.Handler, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready == nil {
		ready, err := h.start()
		if err != nil {
			return nil, err
		}
		h.ready = ready
	}
	return h.ready, nil
}

func (h *whenDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.lastSeen.Store(time.Now().UnixNano())
	d, err := h.dashboard()
	if err != nil {
		dockerUnavailablePage(w, err.Error())
		return
	}
	d.ServeHTTP(w, r)
}

// closeUnused calls closeIt when nobody has looked at the error page for
// after: closing its tab sends nothing, and the process would keep the port.
func (h *whenDocker) closeUnused(after time.Duration, closeIt func()) {
	h.lastSeen.Store(time.Now().UnixNano())
	for range time.Tick(after / 10) {
		h.mu.Lock()
		ready := h.ready != nil
		h.mu.Unlock()
		if ready {
			return // the dashboard has its own WatchIdle
		}
		if time.Since(time.Unix(0, h.lastSeen.Load())) > after {
			log.Printf("Docker is not available and the page is closed, shutting down")
			closeIt()
			return
		}
	}
}

// alreadyRuns says whether a GODockerHV (also an older one, "DockerHV")
// answers at url.
func alreadyRuns(url string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return strings.Contains(string(page), "DockerHV")
}
