# 1. Introduction: desktop and server mode

## What GODockerHV does

Each VM is a Docker container that runs QEMU with KVM. The container holds
nothing you need to keep: the VM's disks, UEFI variables, TPM state and
settings (`vm.json`) live in the VM's folder under the disks folder. If a
container is lost, the VM can be rebuilt from its folder (see
[Recover](04-everyday.md#recover)).

A VM is reached through ports the dashboard shows in its row:

- **noVNC**: the console in your browser;
- **VNC**: the same screen for a VNC client (e.g. Remmina, TigerVNC),
  usually snappier than noVNC;
- **RDP** and **SSH**: forwarded to the guest's ports 3389 and 22.

On this machine these ports listen on `127.0.0.1` only. On a remote host
they listen on all of its addresses.

## Two modes

GODockerHV is installed in one of two modes. Only one can be installed on
a machine; both use port 7070 unless you choose another.

| | Desktop | Server |
|---|---|---|
| For | the machine you sit at | a machine others use over the network |
| Starts | from the application menu | with the machine (systemd) |
| Listens on | `127.0.0.1` only | all addresses |
| Connection | HTTP | HTTPS (self-signed certificate by default) |
| Login | none | required: admins and operators |
| Stops | when you close its browser tab | never |
| Audit log | no | yes |

Closing the app never stops VMs: they keep running in Docker.

Both modes can manage other machines over SSH (see
[Remote hosts](08-hosts.md)).

## Important

The app controls Docker, so it can do anything root can do on the
machine. In server mode, never make its port reachable from the internet;
from outside, use a VPN.

## The dashboard

- The top bar: **Add/Remove Hosts**, **Reload**, **Clusters**, and in
  server mode **Audit**, **Users**, your name (to change your password)
  and **Log out**.
- One section per host. Its bar shows the host's name, OS, kernel, the
  GODockerHV version, CPU and memory use, and the host's buttons:
  **Networks**, **Network map**, **Autostart**, **New VM** (this machine),
  and **Create**/**Rebuild**, **Recover**, **Restore…**, **Clean**.
- Two tabs per host: **VMs** and **Stacks** (Docker containers, see
  [Containers and stacks](12-stacks.md)).
- One row per VM: name, OS, status, network, address, ports, autostart,
  and the actions. A second row shows CPU, memory and disk use, and the
  stacks the VM is on.

Click a column header to sort. Hover over any button to see what it does
and why it might be disabled.
