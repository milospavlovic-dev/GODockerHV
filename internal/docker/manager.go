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
	mu      sync.Mutex
	clients map[string]*client.Client
}

func NewClientManager() *ClientManager {
	return &ClientManager{clients: map[string]*client.Client{}}
}

// Seed pre-populates the cache for a node whose client the caller already
// built and verified (e.g. main.go's existing local-socket connect+Ping+
// friendly-error-page dance) — skips re-dialing/re-pinging.
func (m *ClientManager) Seed(name string, cli *client.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clients[name] = cli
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
	m.mu.Lock()
	defer m.mu.Unlock()

	if cli, ok := m.clients[name]; ok {
		return cli, nil
	}

	cli, err := dial(sshHost, password)
	if err != nil {
		return nil, err
	}
	if _, err := cli.Ping(context.Background()); err != nil {
		return nil, fmt.Errorf("connecting to %q: %w", name, err)
	}
	m.clients[name] = cli
	go sweepInBackground(cli)
	return cli, nil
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
	delete(m.clients, name)
}

func dial(sshHost, password string) (*client.Client, error) {
	if sshHost == "" {
		return NewClient()
	}

	if password != "" {
		dialer := passwordSSHDialContext(sshHost, password)
		return client.NewClientWithOpts(
			client.WithHTTPClient(&http.Client{Transport: &http.Transport{DialContext: dialer}}),
			client.WithHost("http://docker.example.com"),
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
