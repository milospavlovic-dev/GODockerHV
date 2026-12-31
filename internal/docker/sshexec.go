package docker

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"

	cliassh "github.com/docker/cli/cli/connhelper/ssh"
)

// RunSSHCommand runs cmd as a single remote shell command on sshHost and
// returns its stdout — used for host-machine info (internal/host.GetRemote)
// that Docker's own API has no equivalent for (CPU/mem/kernel come from
// /proc and /etc/os-release on the node's OS, not anything Docker exposes).
//
// Same two auth paths as ClientManager.Get: password == "" goes through
// the system `ssh` binary (key-based auth, the user's own config/
// known_hosts/agent — exactly the trust model `ssh <ssh_host>` itself
// would use); a non-empty password dials a native Go SSH client whose host
// key is pinned on first use (hostKeys), for hosts with no key set up yet.
//
// A password host reuses one pooled connection (passwordTunnels): this is
// polled every 3 s per remote host.
func RunSSHCommand(ctx context.Context, sshHost, password, cmd string) (string, error) {
	if password != "" {
		return runSSHCommandPassword(ctx, sshHost, password, cmd)
	}
	return runSSHCommandKey(ctx, sshHost, cmd)
}

func runSSHCommandKey(ctx context.Context, sshHost, cmd string) (string, error) {
	sp, err := cliassh.ParseURL("ssh://" + sshHost) // it may name a port
	if err != nil {
		return "", fmt.Errorf("parsing ssh_host: %w", err)
	}
	out, err := exec.CommandContext(ctx, "ssh", sp.Args(cmd)...).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("ssh %s: %s", sshHost, bytes.TrimSpace(ee.Stderr))
		}
		return "", fmt.Errorf("ssh %s: %w", sshHost, err)
	}
	return string(out), nil
}

// runSSHCommandPassword runs cmd on the host's pooled SSH connection
// (passwordTunnels), so polling doesn't log in anew every few seconds.
func runSSHCommandPassword(ctx context.Context, sshHost, password, cmd string) (string, error) {
	sp, err := cliassh.ParseURL("ssh://" + sshHost)
	if err != nil {
		return "", fmt.Errorf("parsing ssh_host: %w", err)
	}
	session, err := passwordTunnels.session(sp, sshHost, password)
	if err != nil {
		return "", fmt.Errorf("opening ssh session: %w", err)
	}
	defer session.Close()

	var stdout, stderr bytes.Buffer
	session.Stdout = &stdout
	session.Stderr = &stderr
	done := make(chan error, 1)
	go func() { done <- session.Run(cmd) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		session.Close()
		return "", fmt.Errorf("running remote command: %w", ctx.Err())
	}
	if err != nil {
		return "", fmt.Errorf("running remote command: %s", bytes.TrimSpace(stderr.Bytes()))
	}
	return stdout.String(), nil
}
