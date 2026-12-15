// Package docker wraps the subset of the Docker Engine SDK this app needs:
// listing/inspecting the QEMU-in-Docker VM containers this tool manages,
// starting/stopping/removing them, and toggling their restart policy.
package docker

import (
	"github.com/docker/docker/client"
)

// ManagedImage is the Docker image tag every VM container this app manages
// runs on top of (built from templates/Dockerfile). Used to scope container
// queries to "VMs this tool owns" without needing a separate registry.
const ManagedImage = "debian13-hypervisor"

// NewClient builds a Docker Engine API client using the same connection
// defaults the `docker` CLI itself uses (DOCKER_HOST env var, or the default
// unix socket), with automatic API version negotiation against the daemon.
func NewClient() (*client.Client, error) {
	return client.NewClientWithOpts(
		client.FromEnv,
		client.WithAPIVersionNegotiation(),
	)
}
