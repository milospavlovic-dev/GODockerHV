// Package k8s makes k3s clusters out of cloud-image VMs: the cluster file,
// its secrets, the install commands cloud-init runs, and the kubeconfig.
package k8s

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"dockerhv/internal/vm"
)

const (
	RoleServer = "server"
	RoleAgent  = "agent"
)

// Node is one VM of a cluster.
type Node struct {
	VM          string `json:"vm"`
	Host        string `json:"host"` // vm.Node name
	Role        string `json:"role"`
	Address     string `json:"address"`  // the node's cluster address (no prefix)
	SSHPort     uint16 `json:"ssh_port"` // its host's published port for the guest's 22
	HostKeyPriv string `json:"host_key_priv"`
	HostKeyPub  string `json:"host_key_pub"`
}

// Cluster is everything the app keeps about a cluster it made. The file
// holds secrets (join token, SSH key, kubeconfig), so it is 0600.
type Cluster struct {
	Name       string    `json:"name"`
	Image      string    `json:"image"` // vm.CloudImage key
	Version    string    `json:"version"`
	User       string    `json:"user"`
	Network    string    `json:"network"` // a custom network's name, or vm.LocalIPNetworkName
	Prefix     int       `json:"prefix"`  // of the node addresses
	APIHost    string    `json:"api_host,omitempty"`
	APIPort    uint16    `json:"api_port,omitempty"` // host port of the server's 6443 (one-host clusters)
	Token      string    `json:"token"`
	SSHKey     string    `json:"ssh_key"` // OpenSSH PEM, the app's own key on every node
	SSHPub     string    `json:"ssh_pub"`
	Nodes      []Node    `json:"nodes"`
	Created    time.Time `json:"created"`
	Kubeconfig string    `json:"kubeconfig,omitempty"` // as k3s wrote it (server https://127.0.0.1:6443)
}

func (c *Cluster) Server() Node {
	for _, n := range c.Nodes {
		if n.Role == RoleServer {
			return n
		}
	}
	return Node{}
}

// Dir is where cluster files live: next to config.json.
func Dir(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "clusters")
}

func path(configPath, name string) string {
	return filepath.Join(Dir(configPath), name+".json")
}

func Save(configPath string, c *Cluster) error {
	if err := vm.ValidateClusterName(c.Name); err != nil {
		return err
	}
	if err := os.MkdirAll(Dir(configPath), 0o700); err != nil {
		return fmt.Errorf("creating the clusters folder: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path(configPath, c.Name) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("writing cluster %s: %w", c.Name, err)
	}
	return os.Rename(tmp, path(configPath, c.Name))
}

func Load(configPath, name string) (*Cluster, error) {
	if err := vm.ValidateClusterName(name); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path(configPath, name))
	if err != nil {
		return nil, fmt.Errorf("reading cluster %s: %w", name, err)
	}
	var c Cluster
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("reading cluster %s: %w", name, err)
	}
	return &c, nil
}

func List(configPath string) ([]*Cluster, error) {
	entries, err := os.ReadDir(Dir(configPath))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Cluster
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		if c, err := Load(configPath, name); err == nil {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func Remove(configPath, name string) error {
	if err := vm.ValidateClusterName(name); err != nil {
		return err
	}
	err := os.Remove(path(configPath, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// NewToken is the secret agents join with.
func NewToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating the join token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// NewKeyPair is an ed25519 key as OpenSSH PEM and authorized_keys line.
func NewKeyPair(comment string) (priv, pub string, err error) {
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generating an SSH key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(sk, comment)
	if err != nil {
		return "", "", fmt.Errorf("encoding an SSH key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pk)
	if err != nil {
		return "", "", err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	if comment != "" {
		line += " " + comment
	}
	return string(pem.EncodeToMemory(block)), line, nil
}
