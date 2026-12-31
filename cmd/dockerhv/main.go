package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"dockerhv/internal/auth"
	"dockerhv/internal/autostart"
	"dockerhv/internal/docker"
	"dockerhv/internal/netd"
	"dockerhv/internal/web"
)

// version is set by the Makefile via -ldflags; empty for a plain go build.
var version string

func appVersion() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	var rev, dirty string
	for _, kv := range info.Settings {
		switch kv.Key {
		case "vcs.revision":
			rev = kv.Value
		case "vcs.modified":
			if kv.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	if len(rev) < 7 {
		return "dev"
	}
	return "dev-" + rev[:7] + dirty
}

// defaultVMsDir mirrors the bash app's $SCRIPT_DIR/vms convention: relative
// to the binary's own location, not the caller's current directory.
func defaultVMsDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "vms"
	}
	return filepath.Join(filepath.Dir(exe), "vms")
}

func defaultTemplatesDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "templates"
	}
	return filepath.Join(filepath.Dir(exe), "templates")
}

// dockerUnavailablePage is served instead of the real dashboard when Docker
// isn't installed or the daemon isn't reachable — a browser page instead of
// a terminal-only log.Fatal, since a user launching via the .desktop icon
// (no terminal attached) would otherwise see nothing at all.
func dockerUnavailablePage(w http.ResponseWriter, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprintf(w, `<!doctype html>
<html><head><meta charset="utf-8"><meta http-equiv="refresh" content="5"><title>GODockerHV — Docker not available</title>
<style>body{font-family:system-ui,sans-serif;max-width:640px;margin:3rem auto;padding:0 1rem;color:#333}
code{background:#f4f4f5;padding:0.15rem 0.4rem;border-radius:3px}</style></head>
<body>
<h1>Docker is not available</h1>
<p>%s</p>
<p>Install Docker Engine — pick your OS from the official list:<br>
<a href="https://docs.docker.com/engine/install/">https://docs.docker.com/engine/install/</a><br>
(Debian instructions directly: <a href="https://docs.docker.com/engine/install/debian/">https://docs.docker.com/engine/install/debian/</a>)</p>
<p>If Docker is already installed, check that the daemon is running:<br>
<code>sudo systemctl start docker</code></p>
<p>and that your user can reach it (in the <code>docker</code> group, or run as root):<br>
<code>sudo usermod -aG docker $USER</code> (then log out and back in)</p>
<p>This page opens the dashboard by itself once Docker answers; after a change of groups, start GODockerHV again.</p>
</body></html>`, html.EscapeString(detail))
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	if runtime.GOOS != "linux" {
		log.Printf("please open %s in your browser", url)
		return
	}
	cmd = exec.Command("xdg-open", url)
	if err := cmd.Start(); err != nil {
		log.Printf("could not open browser: %v", err)
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "netd" {
		runNetd()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "autostart" {
		runAutostart()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		runBackupHelper(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup-schedule" {
		if err := runBackupSchedule(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "stacks-folder" {
		if err := runStacksFolder(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup-folder" {
		if err := runBackupFolder(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "user" {
		if err := runUser(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	port := flag.Int("port", 7070, "port to bind the dashboard server on")
	service := flag.Bool("service", false, "run as a network service: listen on all addresses over HTTPS with login (users: dockerhv user add); no browser, no idle shutdown")
	tlsCert := flag.String("tls-cert", "", "service mode: TLS certificate (default: a self-signed one in tls/ next to config.json)")
	tlsKey := flag.String("tls-key", "", "service mode: TLS private key, with --tls-cert")
	noBrowser := flag.Bool("no-browser", false, "don't auto-open a browser tab")
	vmsDir := flag.String("vms-dir", defaultVMsDir(), "directory for this app's own per-VM bookkeeping (logs, future vm.json)")
	configPath := flag.String("config", "", "path to config.json (default: <vms-dir>/../config.json)")
	templatesDir := flag.String("templates-dir", defaultTemplatesDir(), "directory containing the Dockerfile build context")
	showVersion := flag.Bool("version", false, "print the version and exit")
	idleTimeout := flag.Duration("idle-timeout", 24*time.Hour, "shut down after this long with no browser activity; 0 disables WatchIdle entirely, which ALSO disables the immediate shutdown-on-tab-close beacon (they share the same loop — see WatchIdle/handleShutdown in internal/web/server.go). For a dev session with no real browser tab polling, prefer a large duration (e.g. 24h) over 0, so a real tab close still releases the port promptly")
	flag.Parse()

	if *showVersion {
		fmt.Println(appVersion())
		return
	}

	if *configPath == "" {
		*configPath = filepath.Join(filepath.Dir(*vmsDir), "config.json")
	}
	docker.SetKnownHostsFile(filepath.Join(filepath.Dir(*configPath), "ssh_known_hosts"))

	bind := fmt.Sprintf("127.0.0.1:%d", *port)
	addr := fmt.Sprintf("http://127.0.0.1:%d/", *port)
	var tlsConfig *tls.Config
	if *service {
		tlsConfig = serviceSetup(*configPath, *tlsCert, *tlsKey)
		bind = fmt.Sprintf(":%d", *port)
		addr = fmt.Sprintf("https://<this host>:%d/", *port)
		*noBrowser = true
		*idleTimeout = 0
	}
	ln, err := net.Listen("tcp", bind)
	if err != nil {
		if !*service && !*noBrowser && alreadyRuns(addr) {
			log.Printf("GODockerHV already runs on %s", addr)
			openBrowser(addr)
			return
		}
		log.Fatalf("failed to bind %s: %v", bind, err)
	}

	httpSrv := &http.Server{ReadHeaderTimeout: 10 * time.Second}
	start := func() (http.Handler, error) {
		cli, err := docker.NewClient()
		if err != nil {
			return nil, fmt.Errorf("could not create a Docker client: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := cli.Ping(ctx); err != nil {
			cli.Close()
			return nil, fmt.Errorf("the Docker daemon is not reachable: %w", err)
		}
		if err := os.MkdirAll(*vmsDir, 0o755); err != nil {
			log.Fatalf("could not create vms dir %s: %v", *vmsDir, err)
		}
		if exe, err := os.Executable(); err == nil {
			if err := docker.RefreshNetd(context.Background(), cli, exe, appVersion()); err != nil {
				log.Printf("updating %s: %v", docker.NetdContainerName, err)
			}
			if err := docker.RefreshAutostart(context.Background(), cli, exe, appVersion()); err != nil {
				log.Printf("updating %s: %v", docker.AutostartContainerName, err)
			}
			if err := docker.RefreshBackupHelper(context.Background(), cli, exe, appVersion()); err != nil {
				log.Printf("updating %s: %v", docker.BackupHelperName, err)
			}
		}
		srv := web.New(cli, *vmsDir, *configPath, *templatesDir, appVersion())
		if *service {
			srv.EnableAuth(auth.UsersPath(*configPath), auth.AuditPath(*configPath))
		}
		// Actual tab close is reported immediately via navigator.sendBeacon to
		// POST /api/shutdown (see static/js/main.js). This WatchIdle timeout is only a
		// fallback for when that beacon doesn't arrive (browser crash, killed
		// process, network loss) — it must stay well above the poll interval
		// plus normal background-tab timer throttling, or an unfocused-but-open
		// tab gets mistaken for a closed one and the server dies out from under
		// the user.
		if *idleTimeout > 0 {
			go srv.WatchIdle(*idleTimeout, func() {
				log.Printf("no browser activity for %s, shutting down", *idleTimeout)
				httpSrv.Close()
			})
		}
		log.Printf("GODockerHV %s listening on %s", appVersion(), addr)
		return srv.Handler(), nil
	}
	app := &whenDocker{start: start}
	if _, err := app.dashboard(); err != nil {
		log.Print(err)
		if !*noBrowser && *idleTimeout > 0 {
			go app.closeUnused(5*time.Minute, func() { httpSrv.Close() })
		}
	}

	if !*noBrowser {
		go openBrowser(addr)
	}

	httpSrv.Handler = app
	if !*service {
		httpSrv.Handler = web.LocalOnly(app)
	}

	if tlsConfig != nil {
		ln = tls.NewListener(ln, tlsConfig)
	}
	if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// serviceSetup checks what service mode can't run without: at least one
// admin, and a TLS certificate (a self-signed one is made if none is given).
func serviceSetup(configPath, certPath, keyPath string) *tls.Config {
	users, err := auth.LoadUsers(auth.UsersPath(configPath))
	if err != nil {
		log.Fatal(err)
	}
	hasAdmin := false
	for _, u := range users.List() {
		hasAdmin = hasAdmin || u.Role == auth.RoleAdmin
	}
	if !hasAdmin {
		log.Fatalf("service mode needs at least one admin; create one with: %s user add <name> --config %s", os.Args[0], configPath)
	}
	if (certPath == "") != (keyPath == "") {
		log.Fatal("give both --tls-cert and --tls-key, or neither")
	}
	if certPath == "" {
		certPath, keyPath = auth.DefaultCertPaths(configPath)
		created, err := auth.EnsureSelfSigned(certPath, keyPath)
		if err != nil {
			log.Fatalf("creating self-signed certificate: %v", err)
		}
		if created {
			log.Printf("created self-signed certificate %s", certPath)
		}
	}
	cfg, fingerprint, err := auth.LoadTLS(certPath, keyPath)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("TLS certificate %s, SHA-256 %s", certPath, fingerprint)
	return cfg
}

// runNetd is the entrypoint of the godockerhv-netd container (see
// docker.EnsureNetd), not something a user runs.
func runNetd() {
	log.SetPrefix("netd ")
	cli, err := docker.NewClient()
	if err != nil {
		log.Fatalf("creating Docker client: %v", err)
	}
	// Run by the app inside the container; the loop itself has no arguments.
	if args := os.Args[2:]; len(args) == 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var err error
		switch args[0] {
		case docker.NetdSetShared:
			err = netd.SetShared(ctx, cli, netd.StatePath("/state"), docker.SharedAddressesFile, args[1])
		case docker.NetdRemoveShared:
			err = netd.RemoveShared(ctx, cli, netd.StatePath("/state"), docker.SharedAddressesFile, args[1])
		default:
			err = fmt.Errorf("unknown netd command %q", args[0])
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	log.Printf("GODockerHV netd %s starting", appVersion())
	if err := netd.Run(context.Background(), cli, "/state"); err != nil {
		log.Fatal(err)
	}
}

// runAutostart is the entrypoint of the godockerhv-autostart container (see
// docker.EnsureAutostart). It stops on SIGTERM without a last record of the
// running VMs: Docker is stopping them too by then.
func runAutostart() {
	log.SetPrefix("autostart ")
	cli, err := docker.NewClient()
	if err != nil {
		log.Fatalf("creating Docker client: %v", err)
	}
	log.Printf("GODockerHV autostart %s starting", appVersion())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := autostart.Run(ctx, cli, "/state", docker.AutostartHostRoot); err != nil {
		log.Fatal(err)
	}
}
