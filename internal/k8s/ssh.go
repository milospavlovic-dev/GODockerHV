package k8s

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// Run runs cmd on a node over conn as user, with the cluster's key. The
// node's host key was put in place by cloud-init, so it is checked
// exactly, never trusted on first use.
func Run(ctx context.Context, conn net.Conn, c *Cluster, n Node, cmd string) (string, error) {
	// Closing conn is what ends a hung command: over a remote host conn is
	// an SSH channel or an `ssh -W` pipe, and neither honours SetDeadline.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer conn.Close()
	signer, err := ssh.ParsePrivateKey([]byte(c.SSHKey))
	if err != nil {
		return "", fmt.Errorf("reading the cluster's SSH key: %w", err)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(n.HostKeyPub))
	if err != nil {
		return "", fmt.Errorf("reading %s's host key: %w", n.VM, err)
	}
	cfg := &ssh.ClientConfig{
		User:            c.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(hostKey),
		Timeout:         15 * time.Second,
	}
	sc, chans, reqs, err := ssh.NewClientConn(conn, n.VM, cfg)
	if err != nil {
		return "", fmt.Errorf("SSH to %s: %w", n.VM, ctxErr(ctx, err))
	}
	client := ssh.NewClient(sc, chans, reqs)
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		return "", fmt.Errorf("SSH session on %s: %w", n.VM, err)
	}
	defer sess.Close()
	var out, errb bytes.Buffer
	sess.Stdout, sess.Stderr = &out, &errb
	if err := sess.Run(cmd); err != nil {
		return out.String(), fmt.Errorf("%s on %s: %w: %s", cmd, n.VM, ctxErr(ctx, err), errb.String())
	}
	return out.String(), nil
}

// ctxErr names the timeout when the context's end closed the connection,
// instead of the bare "EOF" that leaves.
func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%w (%v)", ctx.Err(), err)
	}
	return err
}
