package web

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// handleConsole proxies a VM's noVNC (its static pages and the websockify
// WebSocket) under /vm/<name>/console/, so in service mode the console is
// reached through this app's own HTTPS and login: the VM's noVNC port stays
// published on 127.0.0.1 and nothing new opens to the network. The VNC
// password still guards the console itself.
func (s *Server) handleConsole(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := vm.ValidateName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The session cookie is SameSite=Strict, so another site can't open
	// this WebSocket with it; checking Origin is the second lock.
	if isWebSocket(r) && !sameOrigin(r) {
		http.Error(w, "cross-origin console connection refused", http.StatusForbidden)
		return
	}
	node, cli, err := s.resolveVMNode(r.Context(), name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	v, err := docker.GetVM(r.Context(), cli, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if v.Status != "running" || v.VNCPort == 0 {
		http.Error(w, name+" is not running", http.StatusConflict)
		return
	}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(int(v.VNCPort)))}
	prefix := "/vm/" + name + "/console"
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = strings.TrimPrefix(pr.In.URL.Path, prefix)
			pr.Out.URL.RawPath = ""
			pr.Out.Header.Del("Cookie")
		},
	}
	if !node.IsLocal() {
		// Through SSH to the node's own 127.0.0.1: works whether the port
		// is published on 0.0.0.0 (made by a desktop app) or only on
		// 127.0.0.1 (made by the node's own service).
		proxy.Transport = s.consoleTransport(node)
	}
	proxy.ServeHTTP(w, r)
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func sameOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && origin.Host != "" && strings.EqualFold(origin.Host, r.Host)
}

// consoleTransport is one HTTP transport per remote host, kept across
// requests so noVNC's many files reuse a few tunnelled connections; each
// new one costs an SSH login (key auth) or a channel (password auth).
func (s *Server) consoleTransport(node vm.Node) *http.Transport {
	key := node.Name + "\x00" + node.SSHHost + "\x00" + node.Password
	if t, ok := s.consoleTransports.Load(key); ok {
		return t.(*http.Transport)
	}
	t := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return docker.DialThroughSSH(ctx, node.SSHHost, node.Password, addr)
		},
		MaxConnsPerHost:     4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	actual, _ := s.consoleTransports.LoadOrStore(key, t)
	return actual.(*http.Transport)
}
