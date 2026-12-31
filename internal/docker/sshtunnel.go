package docker

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/docker/cli/cli/connhelper/commandconn"
	cliassh "github.com/docker/cli/cli/connhelper/ssh"
	"golang.org/x/crypto/ssh"
)

// DialThroughSSH opens a TCP connection to addr as seen from sshHost
// itself, carried over SSH (ssh -W, or a direct-tcpip channel with a
// password): a remote VM's ports can then stay published on that host's
// 127.0.0.1 and still be reached from here. Same two auth paths as dial in
// manager.go.
func DialThroughSSH(ctx context.Context, sshHost, password, addr string) (net.Conn, error) {
	sp, err := cliassh.ParseURL("ssh://" + sshHost)
	if err != nil {
		return nil, fmt.Errorf("parsing ssh_host: %w", err)
	}
	if password == "" {
		args := append([]string{"-o", "ConnectTimeout=10", "-W", addr}, sp.Args()...)
		return commandconn.New(ctx, "ssh", args...)
	}
	return passwordTunnels.dial(sp, sshHost, password, "tcp", addr)
}

// DialUnixThroughSSH opens a unix socket on sshHost over the pooled SSH
// connection. Password hosts only: `ssh -W` can't open a unix socket, so a
// key-auth host gets an error and the caller goes without.
func DialUnixThroughSSH(sshHost, password, path string) (net.Conn, error) {
	if password == "" {
		return nil, fmt.Errorf("unix sockets on %s need a password host", sshHost)
	}
	sp, err := cliassh.ParseURL("ssh://" + sshHost)
	if err != nil {
		return nil, fmt.Errorf("parsing ssh_host: %w", err)
	}
	return passwordTunnels.dial(sp, sshHost, password, "unix", path)
}

// passwordTunnels keeps one SSH connection per host and opens every
// tunnel and command as a channel on it (the dashboard polls each host
// every 3 s): noVNC fetches dozens of files at once, and a
// new SSH login for each runs into sshd's MaxStartups (refused logins,
// half the files failing).
var passwordTunnels = &tunnelPool{clients: map[string]*ssh.Client{}, logins: map[string]*sync.Mutex{}}

type tunnelPool struct {
	mu      sync.Mutex // guards the maps, never held during a login
	clients map[string]*ssh.Client
	logins  map[string]*sync.Mutex // one login per host at a time
}

// channelTimeout is how long a host may take to open a channel on its
// pooled connection. One that went away without closing it would
// otherwise hang the caller until the kernel gives up, minutes later.
const channelTimeout = 10 * time.Second

func (p *tunnelPool) dial(sp *cliassh.Spec, sshHost, password, network, addr string) (net.Conn, error) {
	var conn net.Conn
	err := p.with(sp, sshHost, password, func(c *ssh.Client) (err error) {
		conn, err = c.Dial(network, addr)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("opening %s through %s: %w", addr, sshHost, err)
	}
	return conn, nil
}

// session opens a command session on the pooled connection.
func (p *tunnelPool) session(sp *cliassh.Spec, sshHost, password string) (*ssh.Session, error) {
	var sess *ssh.Session
	err := p.with(sp, sshHost, password, func(c *ssh.Client) (err error) {
		sess, err = c.NewSession()
		return err
	})
	return sess, err
}

// with runs open on the host's pooled connection. When the connection is
// dead (host rebooted, network dropped) it forgets it and logs in again
// once.
func (p *tunnelPool) with(sp *cliassh.Spec, sshHost, password string, open func(*ssh.Client) error) error {
	key := sshHost + "\x00" + password
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var client *ssh.Client
		if client, err = p.client(sp, key, password); err != nil {
			return err
		}
		// Closing the connection is the only way to end a channel request.
		dead := time.AfterFunc(channelTimeout, func() { p.forget(key, client) })
		err = open(client)
		if !dead.Stop() && err != nil {
			return fmt.Errorf("%s does not answer: %w", sshHost, err)
		}
		if err == nil {
			return nil
		}
		if _, isOpenErr := err.(*ssh.OpenChannelError); isOpenErr {
			return err
		}
		p.forget(key, client)
	}
	return err
}

func (p *tunnelPool) client(sp *cliassh.Spec, key, password string) (*ssh.Client, error) {
	p.mu.Lock()
	login := p.logins[key]
	if login == nil {
		login = &sync.Mutex{}
		p.logins[key] = login
	}
	p.mu.Unlock()

	login.Lock()
	defer login.Unlock()
	p.mu.Lock()
	c := p.clients[key]
	p.mu.Unlock()
	if c != nil {
		return c, nil
	}
	c, err := sshLogin(sp, password)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.clients[key] = c
	p.mu.Unlock()
	return c, nil
}

func (p *tunnelPool) forget(key string, c *ssh.Client) {
	p.mu.Lock()
	if p.clients[key] == c {
		delete(p.clients, key)
	}
	p.mu.Unlock()
	c.Close()
}
