package docker

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/docker/cli/cli/connhelper"
	"github.com/docker/docker/client"
)

// ClientManager caches one Docker Engine API connection per configured
// node, keyed by node name — takes bare (name, sshHost) strings rather
// than a vm.Node so this package doesn't import internal/vm (which already
// imports this package for ManagedImage/Create, so the reverse import
// would cycle — same reason internal/docker/containers.go reads a VM's
// network assignment via a raw vm.json field read instead of importing
// internal/vm).
type ClientManager struct {
	mu      sync.Mutex // never held while dialing: one dead host must not stop the others
	clients map[hostKey]*client.Client
	dials   map[hostKey]*clientDial
	dial    func(sshHost, password string) (*client.Client, error)
}

// hostKey is a host with the settings its connection was made with: while
// they are being changed, requests with the old and the new ones overlap,
// and neither may get the other's machine.
type hostKey struct{ name, sshHost, password string }

// clientDial is a connection attempt that every request for that host
// shares; a failed one is kept for dialRetry, so polls don't each wait for
// a dead host again.
type clientDial struct {
	done    chan struct{}
	cli     *client.Client
	err     error
	retryAt time.Time
}

const (
	pingTimeout = 15 * time.Second
	dialRetry   = 10 * time.Second
	// soonWait is how long GetSoon waits for a host it has no connection to.
	soonWait = 2 * time.Second
)

func NewClientManager() *ClientManager {
	return &ClientManager{clients: map[hostKey]*client.Client{}, dials: map[hostKey]*clientDial{}, dial: dial}
}

// Seed pre-populates the cache for a node whose client the caller already
// built and verified (e.g. main.go's existing local-socket connect+Ping+
// friendly-error-page dance) — skips re-dialing/re-pinging.
func (m *ClientManager) Seed(name string, cli *client.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clients[hostKey{name: name}] = cli
	if cli != nil {
		go sweepInBackground(cli)
	}
}

// Get returns a cached client for this node, dialing (and caching) lazily
// on first use. sshHost == "" means the local machine's own Docker socket
// (NewClient's existing DOCKER_HOST/unix-socket defaults) — every existing
// call site keeps working unchanged by passing the local node's empty
// sshHost. A non-empty sshHost connects over SSH: with password == "", via
// connhelper (the same mechanism `docker -H ssh://...`/`docker context`
// use — reuses the caller's own ssh keys/config/agent as-is, no new
// credential storage here); with a non-empty password, via a native Go SSH
// client instead (see sshpassword.go) — an explicitly lower-security
// convenience path for hosts with no key-based auth set up.
func (m *ClientManager) Get(name, sshHost, password string) (*client.Client, error) {
	cli, d := m.connect(name, sshHost, password)
	if cli != nil {
		return cli, nil
	}
	<-d.done
	return d.cli, d.err
}

// GetSoon is Get for the dashboard's polls: a host it isn't connected to
// yet gets soonWait, and the attempt goes on in the background for the next
// poll.
func (m *ClientManager) GetSoon(name, sshHost, password string) (*client.Client, error) {
	cli, d := m.connect(name, sshHost, password)
	if cli != nil {
		return cli, nil
	}
	select {
	case <-d.done:
		return d.cli, d.err
	case <-time.After(soonWait):
		return nil, fmt.Errorf("still connecting to %q", name)
	}
}

func (m *ClientManager) connect(name, sshHost, password string) (*client.Client, *clientDial) {
	key := hostKey{name, sshHost, password}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cli, ok := m.clients[key]; ok {
		return cli, nil
	}
	if d := m.dials[key]; d != nil {
		select {
		case <-d.done:
			if time.Now().Before(d.retryAt) {
				return nil, d
			}
		default:
			return nil, d
		}
	}
	d := &clientDial{done: make(chan struct{})}
	m.dials[key] = d
	go m.run(d, key)
	return nil, d
}

func (m *ClientManager) run(d *clientDial, key hostKey) {
	cli, err := m.dial(key.sshHost, key.password)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
		if _, perr := cli.Ping(ctx); perr != nil {
			cli.Close()
			cli, err = nil, fmt.Errorf("connecting to %q: %w", key.name, perr)
		}
		cancel()
	}
	m.mu.Lock()
	d.cli, d.err, d.retryAt = cli, err, time.Now().Add(dialRetry)
	// Not kept after a Forget during the attempt.
	if m.dials[key] == d && err == nil {
		m.clients[key] = cli
		delete(m.dials, key)
	}
	m.mu.Unlock()
	close(d.done)
	if err == nil {
		go sweepInBackground(cli)
	}
}

func sweepInBackground(cli *client.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	SweepHelpers(ctx, cli)
}

// Forget drops a cached connection so the next Get retries from scratch —
// call this when an operation against a node's client fails, so a remote
// host coming back online (or a since-corrected ssh_host) doesn't require
// restarting dockerhv.
func (m *ClientManager) Forget(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.clients {
		if key.name == name {
			m.drop(key)
		}
	}
	for key := range m.dials {
		if key.name == name {
			delete(m.dials, key)
		}
	}
}

// ForgetClient is Forget for one connection that turned out dead.
func (m *ClientManager) ForgetClient(cli *client.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, c := range m.clients {
		if c == cli {
			m.drop(key)
		}
	}
}

func (m *ClientManager) drop(key hostKey) {
	if cli := m.clients[key]; cli != nil {
		cli.Close() // its idle connections only; requests under way go on
	}
	delete(m.clients, key)
}

// remoteDaemonHost stands in for a host reached through a dialer; docker/cli's
// connection helper uses the same one.
const remoteDaemonHost = "http://docker.example.com"

func isRemote(cli *client.Client) bool { return cli.DaemonHost() == remoteDaemonHost }

func dial(sshHost, password string) (*client.Client, error) {
	if sshHost == "" {
		return NewClient()
	}

	if password != "" {
		dialer := passwordSSHDialContext(sshHost, password)
		return client.NewClientWithOpts(
			client.WithHTTPClient(&http.Client{Transport: &http.Transport{DialContext: dialer}}),
			client.WithHost(remoteDaemonHost),
			client.WithDialContext(dialer),
			client.WithAPIVersionNegotiation(),
		)
	}

	helper, err := connhelper.GetConnectionHelper("ssh://" + sshHost)
	if err != nil {
		return nil, fmt.Errorf("building ssh connection helper: %w", err)
	}
	return client.NewClientWithOpts(
		client.WithHTTPClient(&http.Client{Transport: &http.Transport{DialContext: helper.Dialer}}),
		client.WithHost(helper.Host),
		client.WithDialContext(helper.Dialer),
		client.WithAPIVersionNegotiation(),
	)
}
