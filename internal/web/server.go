package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/docker/docker/client"

	"dockerhv/internal/auth"
	"dockerhv/internal/docker"
	"dockerhv/internal/host"
	"dockerhv/internal/qmp"
	"dockerhv/internal/vm"
)

//go:embed static
var staticFS embed.FS

type Server struct {
	mux     *http.ServeMux
	cli     *client.Client // the local node's client — unchanged meaning/usage for every existing handler
	clients *docker.ClientManager

	// consoleTransports holds one *http.Transport per remote host for the
	// console proxy (see consoleTransport).
	consoleTransports sync.Map
	// remoteVersions caches each remote host's GODockerHV (remoteApp).
	remoteVersions sync.Map
	vmsDir         string // this project's own vms/<name>/ bookkeeping root
	configPath     string
	templatesDir   string // Dockerfile build context
	version        string
	lastSeen       atomic.Int64         // UnixNano: handleShutdown compares it with the beacon's exact time
	auth           *authState           // nil in desktop mode (see EnableAuth)
	routes         map[string]auth.Role // every registered pattern and the role it needs

	cloud       cloudDownloads // cloud images being downloaded, per host
	clusterJobs clusterJobs    // k8s clusters being made

	busy atomic.Int64 // jobs and changing requests under way: WatchIdle waits for them

	consoles atomic.Int64 // VM consoles open through handleConsole

	jobsMu sync.Mutex
	jobs   map[string]*vmJob // backup/restore per jobKey (see handlers_backup.go)

	stackActions sync.Map // the stacks an action runs on, by jobKey

	backupStatusMu sync.Mutex
	backupStatus   map[string]cachedBackupStatus // per node (see handlers_backupsched.go)
}

// New takes the local node's client, already connected and pinged by
// cmd/dockerhv/main.go (which shows its own error page if that fails).
// clients is seeded with it so the local node is never re-dialed; remote
// hosts are dialed through clients on first use.
func New(cli *client.Client, vmsDir, configPath, templatesDir, version string) *Server {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		log.Fatal(err)
	}

	clients := docker.NewClientManager()
	clients.Seed(vm.LocalNodeName, cli)

	s := &Server{mux: http.NewServeMux(), routes: map[string]auth.Role{}, jobs: map[string]*vmJob{}, backupStatus: map[string]cachedBackupStatus{}, cli: cli, clients: clients, vmsDir: vmsDir, configPath: configPath, templatesDir: templatesDir, version: version}
	s.lastSeen.Store(time.Now().UnixNano())

	s.route("/static/", rolePublic, http.StripPrefix("/static/", http.FileServer(http.FS(sub))).ServeHTTP)
	s.route("GET /login", rolePublic, s.handleLoginPage)
	s.route("POST /api/login", rolePublic, s.handleLogin)
	s.route("POST /api/logout", auth.RoleOperator, s.handleLogout)
	s.route("GET /api/session", auth.RoleOperator, s.handleSession)
	s.route("GET /vm/{name}/console/", auth.RoleOperator, s.handleConsole)
	s.route("GET /node/{node}/vm/{name}/console/", auth.RoleOperator, s.handleConsole)
	s.route("GET /{$}", auth.RoleOperator, func(w http.ResponseWriter, r *http.Request) {
		data, err := staticFS.ReadFile("static/index.html")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data = bytes.Replace(data, []byte("%APP_VERSION%"), []byte(html.EscapeString(s.version)), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})
	s.route("GET /api/host", auth.RoleOperator, s.handleHostInfo)
	s.route("GET /api/image/status", auth.RoleOperator, s.handleImageStatus)
	s.route("POST /api/image/build", auth.RoleAdmin, s.handleBuildImage)
	s.route("GET /api/clean/status", auth.RoleOperator, s.handleCleanStatus)
	s.route("POST /api/clean", auth.RoleAdmin, s.handleClean)
	s.route("GET /api/vms", auth.RoleOperator, s.handleListVMs)
	s.route("GET /api/vms/orphaned", auth.RoleOperator, s.handleListOrphans)
	s.route("POST /api/vms/{name}/recreate", auth.RoleAdmin, s.handleRecreateVM)
	s.route("POST /api/vms/{name}/start", auth.RoleOperator, s.handleStartVM)
	s.route("POST /api/vms/{name}/stop", auth.RoleOperator, s.handleStopVM)
	s.route("POST /api/vms/{name}/autostart", auth.RoleAdmin, s.handleSetAutostart)
	s.route("POST /api/autostart", auth.RoleAdmin, s.handleSaveAutostartOrder)
	s.route("DELETE /api/vms/{name}", auth.RoleAdmin, s.handleDeleteVM)
	s.route("GET /api/vms/{name}/config", auth.RoleOperator, s.handleGetVMConfig)
	s.route("GET /api/vms/{name}/vnc-password", auth.RoleOperator, s.handleGetVNCPassword)
	s.route("GET /api/vms/{name}/log", auth.RoleOperator, s.handleVMLog)
	s.route("POST /api/vms/{name}/modify", auth.RoleAdmin, s.handleModifyVM)
	s.route("POST /api/vms/{name}/network", auth.RoleAdmin, s.handleSetVMNetwork)
	s.route("POST /api/vms/{name}/stacks", auth.RoleAdmin, s.handleSetVMStacks)
	s.route("GET /api/containers", auth.RoleOperator, s.handleListContainers)
	s.route("GET /api/containers/{name}/log", auth.RoleOperator, s.handleContainerLog)
	for _, a := range []string{"start", "stop", "restart"} {
		s.route("POST /api/containers/{name}/"+a, auth.RoleAdmin, s.containerActionHandler(a))
		s.route("POST /api/stacks/{name}/"+a, auth.RoleAdmin, s.stackActionHandler(a))
	}
	s.route("GET /api/stacks/{name}/networks", auth.RoleOperator, s.handleStackNetworks)
	s.route("GET /api/stacks-folder", auth.RoleOperator, s.handleGetStacksFolder)
	s.route("POST /api/stacks-folder", auth.RoleAdmin, s.handleSetStacksFolder)
	s.route("GET /api/images/search", auth.RoleAdmin, s.handleSearchImages)
	s.route("GET /api/images/tags", auth.RoleAdmin, s.handleImageTags)
	s.route("POST /api/compose", auth.RoleAdmin, s.handleCreateStack)
	s.route("GET /api/compose/{name}/file", auth.RoleAdmin, s.handleGetStackFile)
	s.route("POST /api/compose/{name}/file", auth.RoleAdmin, s.handleSaveStackFile)
	s.route("DELETE /api/compose/{name}", auth.RoleAdmin, s.handleDeleteStack)
	for _, a := range []string{"start", "stop", "restart", "update", "rollback"} {
		s.route("POST /api/compose/{name}/"+a, auth.RoleOperator, s.composeActionHandler(a))
	}
	for _, a := range []string{"deploy", "down"} {
		s.route("POST /api/compose/{name}/"+a, auth.RoleAdmin, s.composeActionHandler(a))
	}
	s.route("GET /api/networks", auth.RoleOperator, s.handleListNetworks)
	s.route("GET /api/netmap", auth.RoleOperator, s.handleNetworkMap)
	s.route("POST /api/networks", auth.RoleAdmin, s.handleCreateNetwork)
	s.route("DELETE /api/networks/{name}", auth.RoleAdmin, s.handleDeleteNetwork)
	s.route("GET /api/shared-addresses", auth.RoleOperator, s.handleListSharedAddresses)
	s.route("PUT /api/shared-addresses/{ip}", auth.RoleAdmin, s.handleSetSharedAddress)
	s.route("DELETE /api/shared-addresses/{ip}", auth.RoleAdmin, s.handleDeleteSharedAddress)
	s.route("GET /api/nodes", auth.RoleOperator, s.handleListNodes)
	s.route("POST /api/nodes", auth.RoleAdmin, s.handleCreateNode)
	s.route("POST /api/nodes/{name}", auth.RoleAdmin, s.handleUpdateNode)
	s.route("DELETE /api/nodes/{name}", auth.RoleAdmin, s.handleDeleteNode)
	s.route("POST /api/nodes/{name}/test", auth.RoleAdmin, s.handleTestNode)
	s.route("GET /api/vms/{name}/snapshots", auth.RoleOperator, s.handleListSnapshots)
	s.route("POST /api/vms/{name}/snapshots", auth.RoleOperator, s.handleCreateSnapshot)
	s.route("POST /api/vms/{name}/snapshots/{snap}/restore", auth.RoleOperator, s.handleRestoreSnapshot)
	s.route("DELETE /api/vms/{name}/snapshots/{snap}", auth.RoleAdmin, s.handleDeleteSnapshot)

	s.route("GET /api/vms/{name}/backups", auth.RoleOperator, s.handleListBackups)
	s.route("POST /api/vms/{name}/backups", auth.RoleAdmin, s.handleBackupVM)
	s.route("POST /api/vms/{name}/backups/{backup}/restore", auth.RoleAdmin, s.handleRestoreBackup)
	s.route("DELETE /api/vms/{name}/backups/{backup}", auth.RoleAdmin, s.handleDeleteBackup)
	s.route("GET /api/restore", auth.RoleAdmin, s.handleListRestore)
	s.route("POST /api/restore", auth.RoleAdmin, s.handleRestoreAs)
	s.route("DELETE /api/restore", auth.RoleAdmin, s.handleDeleteFoundBackup)
	s.route("GET /api/restore/job", auth.RoleAdmin, s.handleRestoreJob)
	s.route("POST /api/backup-folder", auth.RoleAdmin, s.handleSetBackupFolder)
	s.route("POST /api/backup-schedule", auth.RoleAdmin, s.handleSetBackupSchedule)
	s.route("POST /api/vms/{name}/backup-settings", auth.RoleAdmin, s.handleSetBackupSettings)
	s.route("GET /api/browse", auth.RoleAdmin, s.handleBrowse)
	s.route("GET /api/audit", auth.RoleAdmin, s.handleAudit)
	s.route("GET /api/users", auth.RoleAdmin, s.handleListUsers)
	s.route("POST /api/users", auth.RoleAdmin, s.handleAddUser)
	s.route("POST /api/users/{name}/role", auth.RoleAdmin, s.handleSetUserRole)
	s.route("POST /api/users/{name}/password", auth.RoleAdmin, s.handleResetUserPassword)
	s.route("DELETE /api/users/{name}", auth.RoleAdmin, s.handleDeleteUser)
	s.route("POST /api/me/password", auth.RoleOperator, s.handleChangeOwnPassword)
	s.route("GET /api/config", auth.RoleAdmin, s.handleGetConfig)
	s.route("POST /api/config", auth.RoleAdmin, s.handleSaveConfig)
	s.route("GET /api/isos", auth.RoleAdmin, s.handleListISOs)
	s.route("GET /api/vms/check-name", auth.RoleAdmin, s.handleCheckName)
	s.route("GET /api/wizard/ports", auth.RoleAdmin, s.handleSuggestPorts)
	s.route("POST /api/vms", auth.RoleAdmin, s.handleCreateVM)
	s.route("GET /api/cloud-images", auth.RoleAdmin, s.handleCloudImages)
	s.route("POST /api/cloud-images/{name}/download", auth.RoleAdmin, s.handleDownloadCloudImage)
	s.route("GET /api/ssh-keys", auth.RoleAdmin, s.handleSSHKeys)
	s.route("GET /api/k3s-versions", auth.RoleAdmin, s.handleK3sVersions)
	s.route("GET /api/clusters", auth.RoleOperator, s.handleListClusters)
	s.route("POST /api/clusters", auth.RoleAdmin, s.handleCreateCluster)
	s.route("GET /api/clusters/{name}/kubeconfig", auth.RoleAdmin, s.handleClusterKubeconfig)
	s.route("DELETE /api/clusters/{name}", auth.RoleAdmin, s.handleDeleteCluster)
	s.route("GET /api/clusters/{name}/state", auth.RoleOperator, s.handleClusterState)
	s.route("POST /api/clusters/{name}/start", auth.RoleAdmin, s.handleClusterStart)
	s.route("POST /api/clusters/{name}/stop", auth.RoleAdmin, s.handleClusterStop)
	s.route("POST /api/clusters/{name}/autostart", auth.RoleAdmin, s.handleClusterAutostart)
	s.route("POST /api/clusters/{name}/nodes", auth.RoleAdmin, s.handleClusterAddNode)
	s.route("DELETE /api/clusters/{name}/nodes/{vm}", auth.RoleAdmin, s.handleClusterRemoveNode)
	s.route("GET /api/clusters/{name}/upgrades", auth.RoleOperator, s.handleClusterUpgrades)
	s.route("POST /api/clusters/{name}/upgrade", auth.RoleAdmin, s.handleClusterUpgrade)
	s.route("POST /api/shutdown", auth.RoleOperator, s.handleShutdown)

	return s
}

// shutdownGracePeriod delays acting on a shutdown beacon just long enough
// for a reloading page's own next request to arrive and cancel it. Both
// pagehide and beforeunload (static/js/main.js) fire this same beacon on an actual tab
// close AND on a plain reload/navigation — there's no DOM signal that tells
// the two apart — so treating the beacon as gospel immediately would kill
// the server out from under a user who merely hit F5.
const shutdownGracePeriod = 3 * time.Second

// consoleClosedGrace is the same for a closed console tab (it keeps the
// desktop app up while open by pinging it, see static/js/console.js): long
// enough for an open dashboard to show it is still there. Browsers let a
// tab hidden for a while run its timers only once a minute.
const consoleClosedGrace = 75 * time.Second

// handleShutdown lets the dashboard signal an intentional tab close (via
// navigator.sendBeacon on pagehide/beforeunload) so the server usually
// exits within shutdownGracePeriod instead of waiting out WatchIdle's full
// idle timeout. It doesn't zero lastSeen itself: a reload's own poll(),
// arriving within the grace period, bumps lastSeen past beaconAt the same
// way any ordinary request does, and that's what distinguishes "reloaded"
// from "actually gone" here — no separate cancellation state needed.
func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	beaconAt := time.Now()
	grace := shutdownGracePeriod
	if r.URL.Query().Get("from") == "console" {
		grace = consoleClosedGrace
	}
	go func() {
		time.Sleep(grace)
		if s.consoles.Load() > 0 {
			return // it asks again when it closes
		}
		if !time.Unix(0, s.lastSeen.Load()).After(beaconAt) {
			s.lastSeen.Store(0)
		}
	}()
	w.WriteHeader(http.StatusNoContent)
}

// handleHostInfo returns live CPU/RAM/kernel/OS stats for a node (?node=,
// default the local machine) — local reads /proc directly; a remote node
// is reached over SSH (see internal/docker.RunSSHCommand and
// internal/host.RemoteInfoScript), since Docker's own API has no
// equivalent for host-machine-level (not container) stats.
func (s *Server) handleHostInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	node, err := s.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if node.IsLocal() {
		json.NewEncoder(w).Encode(host.Get())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	raw, err := docker.RunSSHCommand(ctx, node.SSHHost, node.Password, host.RemoteInfoScript)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	info, err := host.GetRemote(node.Name, raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if app, ok := s.remoteApp(ctx, node); ok {
		info.AppVersion = app.Version
		if info.AppVersion == "" {
			info.AppVersion = "none"
		}
		if app.Port > 0 {
			info.AppURL = "https://" + net.JoinHostPort(sshHostName(node.SSHHost), strconv.Itoa(app.Port)) + "/"
		}
	}
	json.NewEncoder(w).Encode(info)
}

type cachedApp struct {
	app vm.RemoteApp
	at  time.Time
}

// remoteApp asks a remote host for its GODockerHV at most once a minute:
// the host bar polls every few seconds, and it only changes with an
// install. ok is false when the host couldn't be asked.
func (s *Server) remoteApp(ctx context.Context, node vm.Node) (vm.RemoteApp, bool) {
	key := node.Name + "\x00" + node.SSHHost
	if c, ok := s.remoteVersions.Load(key); ok && time.Since(c.(cachedApp).at) < time.Minute {
		return c.(cachedApp).app, true
	}
	app, err := vm.DiscoverApp(ctx, node.SSHHost, node.Password)
	if err != nil {
		return vm.RemoteApp{}, false
	}
	s.remoteVersions.Store(key, cachedApp{app: app, at: time.Now()})
	return app, true
}

// handleListVMs queries every configured node (not just the local one) and
// merges the results, tagging each VM with which node it's on. A node
// that's currently unreachable is skipped rather than failing the whole
// request — its VMs just won't show up until it's reachable again, same
// tolerance as handleListOrphans. A remote node's allocation, network and
// guest memory come over SSH (remoteVMDetails).
func (s *Server) handleListVMs(w http.ResponseWriter, r *http.Request) {
	nodes := vm.LoadNodes(s.configPath, s.vmsDir)
	lists := make([][]docker.VM, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lists[i] = s.listedVMs(r.Context(), n)
		}()
	}
	wg.Wait()
	all := []docker.VM{}
	for _, l := range lists {
		all = append(all, l...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(all)
}

// remoteListTimeout is how long the VM table waits for a remote host that
// doesn't answer; the other hosts' VMs are in the same reply.
const remoteListTimeout = 10 * time.Second

// listedVMs lists one host's VMs for the table, nothing when it can't be reached.
func (s *Server) listedVMs(ctx context.Context, n vm.Node) []docker.VM {
	cli, err := s.clients.GetSoon(n.Name, n.SSHHost, n.Password)
	if err != nil {
		return nil
	}
	if !n.IsLocal() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remoteListTimeout)
		defer cancel()
	}
	vms, err := docker.ListVMs(ctx, cli)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// The connection is dead: the next poll dials again, in the
			// background (GetSoon).
			s.clients.ForgetClient(cli)
		}
		return nil
	}
	if !n.IsLocal() {
		s.remoteVMDetails(ctx, n, vms)
	}
	s.applyLastBackups(ctx, n.Name, cli, vms)
	docker.MarkOutdated(ctx, cli, vms)
	for i := range vms {
		vms[i].Node = n.Name
		if n.IsLocal() && vms[i].Status == "running" {
			sock := filepath.Join(s.vmsDir, vms[i].Name, "qmp-stats.sock")
			if total, used, ok := qmp.GuestMemory(sock, 300*time.Millisecond); ok {
				vms[i].GuestMemTotalMB, vms[i].GuestMemUsedMB = total, used
			}
		}
	}
	return vms
}

// remoteVMDetails reads what a local VM's figures come from local files and
// sockets for: vm.json and disk sizes with one SSH command, and each running
// VM's balloon stats over its QMP stats socket on that host (password hosts
// only, see docker.DialUnixThroughSSH).
func (s *Server) remoteVMDetails(ctx context.Context, n vm.Node, vms []docker.VM) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		docker.ApplyRemoteDetails(ctx, n.SSHHost, n.Password, vms)
	}()
	if n.Password != "" {
		for i := range vms {
			sock := vms[i].StatsSocket()
			if vms[i].Status != "running" || sock == "" {
				continue
			}
			wg.Add(1)
			go func(v *docker.VM) {
				defer wg.Done()
				c, err := docker.DialUnixThroughSSH(n.SSHHost, n.Password, sock)
				if err != nil {
					return
				}
				if total, used, ok := qmp.GuestMemoryOver(c, time.Second); ok {
					v.GuestMemTotalMB, v.GuestMemUsedMB = total, used
				}
			}(&vms[i])
		}
	}
	wg.Wait()
}

// requireCSRFGuard blocks cross-origin CSRF against every state-changing
// endpoint: a browser can't attach a custom header to a cross-origin
// request without a CORS preflight, and this server never answers one (no
// Access-Control-Allow-Origin anywhere), so the browser refuses to send the
// real request at all. static/js/api.js's callAPI/callAPIJSON attach this header on
// every call (see withCSRFGuard). /api/shutdown is exempt: it's fired via
// navigator.sendBeacon on tab close, which can't set custom headers — its
// worst case is a spurious early idle-shutdown of this same local server,
// not a state change worth gating.
func requireCSRFGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.URL.Path != "/api/shutdown" {
			if r.Header.Get("X-Dockerhv-Request") == "" {
				http.Error(w, "missing required header", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Handler wraps the mux so every request — in particular the dashboard's
// periodic polling of /api/vms and /api/host — resets the idle timer that
// WatchIdle checks, since nothing else releases the port when the browser
// tab/window is closed.
func (s *Server) Handler() http.Handler {
	guarded := requireCSRFGuard(s.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.lastSeen.Store(time.Now().UnixNano())
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			defer s.working()()
		}
		// No other site may show the dashboard in a frame and have the
		// user click in it unknowingly.
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// Answers include VNC passwords and VM configs: no cache,
			// shared or not, may keep them.
			w.Header().Set("Cache-Control", "no-store")
		}
		guarded.ServeHTTP(w, r)
	})
}

// LocalOnly wraps desktop mode's handler, which has no login and trusts
// that only this machine can reach 127.0.0.1. A web page can still get
// there by DNS rebinding (its own name re-pointed at 127.0.0.1), which
// makes the browser treat it as same-origin; the Host header it sends is
// still that name, so only loopback names are answered.
func LocalOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "this desktop app only answers to 127.0.0.1 or localhost", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(hostport string) bool {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = strings.Trim(hostport, "[]")
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// working keeps WatchIdle from ending the app until the returned func is
// called: a closed tab must not leave a VM shut down for a backup, or a
// change half made.
func (s *Server) working() func() {
	s.busy.Add(1)
	return func() { s.busy.Add(-1) }
}

// WatchIdle blocks until no request has been seen for timeout, then calls
// onIdle. Intended to auto-shutdown once the browser that was polling this
// server closes, so the port is freed without the user having to kill the
// process by hand.
func (s *Server) WatchIdle(timeout time.Duration, onIdle func()) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if s.busy.Load() == 0 && time.Since(time.Unix(0, s.lastSeen.Load())) > timeout {
			onIdle()
			return
		}
	}
}
