package docker

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	cliassh "github.com/docker/cli/cli/connhelper/ssh"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// hostKeys pins the SSH host key of every password host on first use. A
// password login sends the password itself to whatever answers, so without
// this a fake SSH server on the LAN (ARP or DNS spoofing) would collect the
// host's password. Key-auth hosts go through the system ssh binary and the
// user's own known_hosts instead.
var hostKeys = &hostKeyStore{}

type hostKeyStore struct {
	mu   sync.Mutex
	path string
	// warned holds the skipped lines already logged, so each is logged
	// once and not on every connection.
	warned map[string]bool
}

// SetKnownHostsFile names the file password hosts' keys are pinned in.
// Until it is set, password hosts are refused.
func SetKnownHostsFile(path string) {
	hostKeys.mu.Lock()
	hostKeys.path = path
	hostKeys.mu.Unlock()
}

// knownKeys is what the known hosts file says about one host.
type knownKeys struct {
	pins    []ssh.PublicKey
	revoked []ssh.PublicKey // every @revoked key, for any host
}

// known reads the file for addr ("host:port").
func (s *hostKeyStore) known(addr string) (knownKeys, error) {
	var k knownKeys
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return k, nil
	}
	if err != nil {
		return k, err
	}
	want := knownhosts.Normalize(addr)
	// Line by line, so one damaged line (a cut-off append) does not hide the
	// pins after it.
	for i, line := range knownHostsLines(data) {
		l := classifyLine(line)
		if c, ok := l.key.(*ssh.Certificate); ok {
			// A pin an earlier version took as a certificate stands for
			// the key inside it: check takes only plain keys now.
			l.key = c.Key
		}
		switch {
		case l.kind == lineInvalid:
			// A line an admin wrote by hand that this app can't read must
			// not stop every password host: it is skipped, and logged.
			s.warnSkipped(i+1, line)
		case l.kind == lineRevoked:
			k.revoked = append(k.revoked, l.key)
		case l.kind == linePin && l.host == want:
			k.pins = append(k.pins, l.key)
		case l.kind == lineDamagedPin && l.host == want:
			// Its next login would otherwise pin whatever key it shows.
			return k, fmt.Errorf("the pinned key for %s is damaged (removing the host and adding it again clears it)", want)
		}
	}
	return k, nil
}

func (s *hostKeyStore) warnSkipped(n int, line []byte) {
	if s.warned == nil {
		s.warned = map[string]bool{}
	}
	if s.warned[string(line)] {
		return
	}
	s.warned[string(line)] = true
	log.Printf("ssh: line %d of %s is not in the form this app reads (host, key type, key; or @revoked or @cert-authority, hosts, key type, key; no comments), so it is skipped", n, s.path)
}

const (
	lineSkip = iota
	linePin
	lineDamagedPin
	lineRevoked
	lineCertAuthority
	lineInvalid
)

type knownHostsLine struct {
	kind int
	host string
	key  ssh.PublicKey
}

// classifyLine reads one line of the known hosts file strictly. The app
// writes only "host type key" lines, so a line is a pin of exactly one
// plain host, a short line (a cut-off append: a damaged pin of its host,
// cleared by removing that host), or an @revoked or @cert-authority line
// of exactly four fields. Anything else (comments, hashed hosts,
// patterns, several hosts, lines glued together) is invalid: known skips
// it with a warning in the log rather than guess at what it means.
func classifyLine(line []byte) knownHostsLine {
	t := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("\ufeff")))
	if len(t) == 0 || t[0] == '#' {
		return knownHostsLine{kind: lineSkip}
	}
	f := bytes.Fields(t)
	if t[0] == '@' {
		kind := lineInvalid
		switch string(f[0]) {
		case "@revoked":
			kind = lineRevoked
		case "@cert-authority":
			kind = lineCertAuthority
		}
		if kind == lineInvalid || len(f) != 4 {
			return knownHostsLine{kind: lineInvalid}
		}
		_, _, key, _, _, err := ssh.ParseKnownHosts(t)
		if err != nil {
			return knownHostsLine{kind: lineInvalid}
		}
		return knownHostsLine{kind: kind, key: key}
	}
	host := string(f[0])
	switch {
	case len(f) > 3 || strings.ContainsAny(host, "*?!|,"):
		return knownHostsLine{kind: lineInvalid}
	case len(f) < 3:
		return knownHostsLine{kind: lineDamagedPin, host: host}
	case !plausibleHost(host):
		return knownHostsLine{kind: lineInvalid}
	}
	_, _, key, _, _, err := ssh.ParseKnownHosts(t)
	if err != nil {
		return knownHostsLine{kind: lineDamagedPin, host: host}
	}
	return knownHostsLine{kind: linePin, host: host, key: key}
}

// plausibleHost refuses host fields a cut-off append glued onto the next
// pin can leave: digits and dots that are no IPv4 address
// ("10.0.10.0.0.8"), or an unclosed bracket ("[10.010.0.0.8").
func plausibleHost(host string) bool {
	h := host
	if strings.HasPrefix(h, "[") {
		i := strings.Index(h, "]:")
		if i < 0 {
			return false
		}
		h = h[1:i]
	} else if strings.Contains(h, "]") {
		return false
	}
	if strings.Trim(h, "0123456789.") == "" {
		return net.ParseIP(h) != nil
	}
	return true
}

// check is the HostKeyCallback for password hosts: an unknown host's key is
// pinned, a known host must show the same key.
func (s *hostKeyStore) check(addr string, _ net.Addr, key ssh.PublicKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return fmt.Errorf("no file to keep SSH host keys in, so the password for %s is not sent", addr)
	}
	// Only plain keys are pinned: a certificate would carry a revoked key
	// past the comparison below.
	if _, ok := key.(*ssh.Certificate); ok {
		return fmt.Errorf("%s showed a certificate as its SSH host key, which is not supported, so the password was not sent", addr)
	}
	kk, err := s.known(addr)
	if err != nil {
		return fmt.Errorf("reading %s: %w", s.path, err)
	}
	keys := kk.pins
	for _, k := range kk.revoked {
		if bytes.Equal(k.Marshal(), key.Marshal()) {
			return fmt.Errorf("the SSH host key of %s (%s) is revoked, so the password was not sent", addr, ssh.FingerprintSHA256(key))
		}
	}
	for _, k := range keys {
		if bytes.Equal(k.Marshal(), key.Marshal()) {
			return nil
		}
	}
	if len(keys) > 0 {
		return fmt.Errorf("the SSH host key of %s has changed (it is now %s), so the password was not sent: something may be posing as that host. If the host was reinstalled, remove it in Hosts and add it again", addr, ssh.FingerprintSHA256(key))
	}
	f, err := os.OpenFile(s.path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("saving the SSH host key of %s: %w", addr, err)
	}
	defer f.Close()
	line := knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
	// After a cut-off last line the pin would be glued onto it and lost.
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			line = "\n" + line
		}
	}
	if _, err := f.WriteString(line); err != nil {
		return fmt.Errorf("saving the SSH host key of %s: %w", addr, err)
	}
	log.Printf("ssh: first connection to %s, its host key %s is trusted from now on", addr, ssh.FingerprintSHA256(key))
	return nil
}

// plainHostKeyAlgorithms is asked of an unknown host: no certificate
// algorithms, since check refuses certificates.
var plainHostKeyAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
	ssh.KeyAlgoRSA, // SHA-1 signatures, for older SSH servers
}

// algorithms lists the host key algorithms to ask addr for, so a host with
// several keys offers the one that was pinned.
func (s *hostKeyStore) algorithms(addr string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	kk, _ := s.known(addr)
	if len(kk.pins) == 0 {
		return plainHostKeyAlgorithms
	}
	var algos []string
	for _, k := range kk.pins {
		if k.Type() == ssh.KeyAlgoRSA {
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		} else {
			algos = append(algos, k.Type())
		}
	}
	return algos
}

// passwordClientConfig is the ssh.ClientConfig of every password login.
func passwordClientConfig(user, password, addr string) *ssh.ClientConfig {
	return &ssh.ClientConfig{
		User:              user,
		Auth:              []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback:   hostKeys.check,
		HostKeyAlgorithms: hostKeys.algorithms(addr),
		Timeout:           10 * time.Second,
	}
}

// ForgetHostKey drops sshHost's pinned key, so the next connection pins
// whatever key it shows. Called when a host is removed from Hosts.
func ForgetHostKey(sshHost string) error {
	sp, err := cliassh.ParseURL("ssh://" + sshHost)
	if err != nil {
		return fmt.Errorf("parsing ssh_host: %w", err)
	}
	port := sp.Port
	if port == "" {
		port = "22"
	}
	want := knownhosts.Normalize(net.JoinHostPort(sp.Host, port))
	hostKeys.mu.Lock()
	defer hostKeys.mu.Unlock()
	if hostKeys.path == "" {
		return nil
	}
	data, err := os.ReadFile(hostKeys.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var kept []string
	for _, line := range knownHostsLines(data) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		// Only this host's own pin lines go, damaged ones too; @ lines stay,
		// dropping a host must not lift a revocation.
		if l := classifyLine(line); (l.kind == linePin || l.kind == lineDamagedPin) && l.host == want {
			continue
		}
		kept = append(kept, string(line)+"\n")
	}
	return replaceFile(hostKeys.path, []byte(strings.Join(kept, "")), 0o600)
}

// replaceFile writes data next to path and renames it over path, so a
// crash or a full disk leaves the old file whole: an empty known hosts
// file would let every password host pin a key again.
func replaceFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	return nil
}

// knownHostsLines splits the file the way an editor shows it: CR line
// ends or CR LF would otherwise hide an @revoked line or a pin
// (ParseKnownHosts stops a line at its first CR).
func knownHostsLines(data []byte) [][]byte {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	return bytes.Split(data, []byte("\n"))
}
