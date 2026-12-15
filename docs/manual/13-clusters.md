# 13. Kubernetes clusters

**Clusters** in the top bar makes and runs small Kubernetes clusters
(k3s) out of this app's VMs. A cluster is a few VMs working as one: one
**server** runs the cluster, the **agents** run your workloads.
Kubernetes spreads your containers (pods) over them and restarts them
elsewhere when a node goes down.

The nodes are cloud-image VMs (see [Cloud image](03-first-vm.md#cloud-image)):
no installer, k3s is installed by cloud-init on their first start. A node
shows **k8s** next to its OS in the VM table.

## A new cluster

**Clusters** → **New cluster…**:

- **Name**: lower case. The VMs become `NAME-server`, `NAME-agent1`, …
- **Image**: Debian 13 or Ubuntu 24.04; downloaded once per host if
  needed.
- **k3s version**: the Kubernetes version.
- **User name**, **SSH public key** (yours, optional) and **Password**
  (optional, for the console): your login on every node.
- **Network**:
  - **All nodes on one host**: a private network is made for them (the
    nodes get addresses in 10.77.x.0/24, one subnet per cluster).
    Simplest; the cluster's API is reached through a port on the host.
  - **Local IP addresses**: every node gets its own address in the
    host's network, so nodes may be on different hosts. Type a free
    **IP address** per node, the **Gateway**, and optionally a **DNS
    server** (empty = the gateway). See [Local IP](07-networks.md#local-ip).
- The node table: **Host**, **vCPU**, **RAM GB** and **Disk GB** per node;
  **Add agent** adds a row.

**Create**. The first start takes a few minutes: each node boots,
installs its packages and k3s, and the agents join the server. The
cluster's card shows the current step; **Progress** shows the details.

The app keeps its own SSH key for the nodes; your key and password are
only for you.

## The cluster card

Each cluster shows its nodes (VM, role, host, address, state, and how
Kubernetes sees the node), the k3s version and the pods that run.

| Button | What it does |
|---|---|
| **Start** | starts the server, waits for Kubernetes, then the agents |
| **Stop** | stops the agents, then the server; guests shut down cleanly |
| **Start with host** | starts the cluster when its hosts start: the server first, the agents 60 s later; it shows in each host's **Autostart** list |
| **Add node…** | one more agent (below) |
| **Remove** (on a node) | Kubernetes moves the node's pods to the other nodes (drain), then the VM is deleted with its disk |
| **Upgrade k3s…** | a newer Kubernetes version, with a way back (below) |
| **Download kubeconfig** | the file `kubectl`, Lens or Headlamp use to reach the cluster |
| **Delete cluster** | removes every node VM with its disk; everything in the cluster is gone |

A cluster made by the GODockerHV of another host shows **made on …**: it
is changed only there.

## kubeconfig

**Download kubeconfig** is ready once every node has joined. The file
already points at an address you can reach:

- **Local IP** clusters: the server's own address, port 6443;
- one-host clusters: the host, on a port from 16443 up. On this machine
  in desktop mode that's `127.0.0.1`; on a server-mode host it's the
  server's address, so kubectl works from your own machine.

```
kubectl --kubeconfig dev.yaml get nodes
```

The kubeconfig gives full control of the cluster: keep it private.

## Add node

**Add node…** adds one agent with the cluster's image and k3s version, and
the same user, SSH keys and password as the other nodes. Choose its
**Host** and its **vCPU**, **RAM GB** and **Disk GB**; on a Local IP
cluster also a free **IP address** and the **Gateway**. A one-host
cluster's new node goes on the same host. It takes a few minutes.

## Upgrade k3s

**Upgrade k3s…** offers the next minor version only (1.33 → 1.34), as
Kubernetes requires.

1. The cluster stops for 1–2 minutes while every node's disk gets a
   snapshot, then starts again.
2. The server is upgraded first, then the agents one at a time; your pods
   keep running on the other nodes meanwhile.
3. If anything fails, every node goes back to its snapshot and the
   cluster runs the old version again.

The snapshot stays in each node's **Snapshots**: delete it when you're
happy with the new version; the next upgrade replaces it.

## Roles

In server mode operators see the clusters and their state; everything
else, including the kubeconfig, is for admins.
