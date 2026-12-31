package docker

import (
	"context"
	"fmt"
	"net"
	"time"

	cliassh "github.com/docker/cli/cli/connhelper/ssh"
	"golang.org/x/crypto/ssh"
)

// dialSSHPassword connects to sshHost (parsed the same way the key-based
// path parses it — reusing docker/cli's own connhelper/ssh.ParseURL rather
// than writing a second [user@]host[:port] parser) using password auth via
// a native Go SSH client, instead of shelling out to the system `ssh`
// binary (what the key-based path in manager.go does via connhelper).
// Chosen specifically so the password never has to touch argv, an
// environment variable, or disk — it exists only as an in-memory
// ssh.AuthMethod for the lifetime of this one connection.
//
// For hosts with no SSH key set up yet (e.g. a fresh install only a root
// password is known for). The host key is pinned on first use (see
// hostKeys); key-based auth (Node.Password empty) goes through the system
// `ssh` binary and the user's own known_hosts instead.
func dialSSHPassword(sshHost, password string) (net.Conn, error) {
	sp, err := cliassh.ParseURL("ssh://" + sshHost)
	if err != nil {
		return nil, fmt.Errorf("parsing ssh_host: %w", err)
	}
	client, err := sshLogin(sp, password)
	if err != nil {
		return nil, err
	}

	session, err := client.NewSession()
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("opening ssh session: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		client.Close()
		return nil, err
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		session.Close()
		client.Close()
		return nil, err
	}

	remoteCmd := "docker system dial-stdio"
	if sp.Path != "" {
		remoteCmd = "docker --host unix://" + sp.Path + " system dial-stdio"
	}
	if err := session.Start(remoteCmd); err != nil {
		session.Close()
		client.Close()
		return nil, fmt.Errorf("starting %q on %s: %w", remoteCmd, sshHost, err)
	}

	return &sshSessionConn{client: client, session: session, stdin: stdin, stdout: stdout}, nil
}

// sshLogin is ssh.Dial with a limit on the whole login: ssh.Dial's own
// timeout covers only the TCP connect, not a host that then says nothing.
func sshLogin(sp *cliassh.Spec, password string) (*ssh.Client, error) {
	port := sp.Port
	if port == "" {
		port = "22"
	}
	addr := net.JoinHostPort(sp.Host, port)
	cfg := passwordClientConfig(sp.User, password, addr)
	conn, err := net.DialTimeout("tcp", addr, cfg.Timeout)
	if err != nil {
		return nil, fmt.Errorf("ssh dial: %w", err)
	}
	conn.SetDeadline(time.Now().Add(loginTimeout))
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("ssh login: %w", err)
	}
	conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

const loginTimeout = 15 * time.Second

// sshSessionConn adapts an SSH session's stdin/stdout pipes into a net.Conn
// — the Docker HTTP client only ever calls Read/Write/Close on what
// DialContext returns, so the deadline methods and Local/RemoteAddr are
// no-ops/dummies, same shape as docker/cli's own commandconn.
type sshSessionConn struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   ioWriteCloser
	stdout  ioReader
}

type ioWriteCloser interface {
	Write([]byte) (int, error)
	Close() error
}

type ioReader interface {
	Read([]byte) (int, error)
}

func (c *sshSessionConn) Read(b []byte) (int, error)  { return c.stdout.Read(b) }
func (c *sshSessionConn) Write(b []byte) (int, error) { return c.stdin.Write(b) }

func (c *sshSessionConn) Close() error {
	c.stdin.Close()
	c.session.Close()
	return c.client.Close()
}

func (c *sshSessionConn) LocalAddr() net.Addr                { return dummyAddr{} }
func (c *sshSessionConn) RemoteAddr() net.Addr               { return dummyAddr{} }
func (c *sshSessionConn) SetDeadline(t time.Time) error      { return nil }
func (c *sshSessionConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *sshSessionConn) SetWriteDeadline(t time.Time) error { return nil }

type dummyAddr struct{}

func (dummyAddr) Network() string { return "ssh" }
func (dummyAddr) String() string  { return "ssh" }

// passwordSSHDialContext is the DialContext-shaped function client.WithDialContext expects.
func passwordSSHDialContext(sshHost, password string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialSSHPassword(sshHost, password)
	}
}
