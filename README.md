<img src="icon.svg" width="96" alt="">

# GODockerHV

[![Release](https://img.shields.io/github/v/release/milospavlovic-dev/GODockerHV)](https://github.com/milospavlovic-dev/GODockerHV/releases/latest)
[![License: AGPL-3.0-only](https://img.shields.io/badge/license-AGPL--3.0--only-blue)](LICENSE)
![Go 1.24+](https://img.shields.io/badge/go-1.24%2B-00ADD8)
![Platform: Linux x86_64](https://img.shields.io/badge/platform-Linux%20x86__64-lightgrey)

Run Windows and Linux virtual machines (QEMU/KVM) as Docker containers and
manage them from a web dashboard: on your own machine and on other
machines over SSH, next to the Docker containers and Compose stacks
already there. It can also build small k3s Kubernetes clusters out of
those VMs.

![The dashboard](docs/screenshots/dashboard.png)

**Download:** installer packages are on the
[Releases](https://github.com/milospavlovic-dev/GODockerHV/releases/latest)
page; see [Install](#install).

## Why

GODockerHV is not a replacement for Proxmox, XCP-ng or libvirt with
Cockpit. For a dedicated hypervisor server those are solved problems.

Its niche is machines that **already run Docker**: a desktop, a developer
workstation, a small server with containers. Nobody wants to install and
maintain a second virtualization stack there. In GODockerHV every VM is a
Docker container. The app installs in a minute, needs no hypervisor OS,
and VMs keep running when the app is closed or restarted. It is meant for
labs, developers, QA and small teams ("one or two servers, ten machines"),
and for people who are not system administrators: no XML, bridges or
storage pools.

## Features

**Virtual machines**
- Windows and Linux templates: UEFI with Secure Boot, TPM 2.0, virtio.
- A wizard for new VMs; change CPU, memory, disks and OS type later with
  **Modify**.
- Ready-to-use Linux VMs from cloud images (Debian 13, Ubuntu 24.04) in
  about 30 seconds: user, SSH key and network set by cloud-init.
- Console in the browser (noVNC), plus VNC, RDP and SSH ports for your own
  clients.
- Clean shutdown through ACPI and the QEMU guest agent; CPU, memory and
  disk use per VM.

**Data**
- Snapshots of a VM's disks.
- Backup and restore to a local or NFS folder, by hand or on a schedule,
  keeping the newest N backups per VM.
- Recover: a VM can be rebuilt from its folder if its container is lost.

**Networks**
- Docker bridge, custom networks between VMs, a VM directly on the LAN
  (macvlan), and "Local IP": a static LAN address that the host itself
  can reach too (routed, no extra MAC on the switch).
- Shared addresses for "Local IP" VMs: a failover cluster's address, an
  availability group listener or a virtual IP that moves between VMs.
- A network map of hosts, networks, VMs and stacks.

**Hosts, containers and clusters**
- Remote hosts over SSH, each with its own VMs, networks and settings.
- Autostart: VMs start in a set order, with delays, after a reboot.
- Docker containers and Compose stacks next to the VMs: status, ports,
  CPU and RAM, logs, start and stop; stacks in a folder of your own with
  edit, deploy, update and rollback.
- k3s Kubernetes clusters made of cloud-image VMs: create, add and remove
  nodes, upgrade k3s (with a snapshot first), download the kubeconfig.

**Two modes**
- **Desktop**: listens on `127.0.0.1` only, no login, starts from the
  application menu and stops when you close its browser tab.
- **Server**: a systemd service on all addresses, HTTPS and login
  required, admin and operator roles, users managed in the dashboard, an
  audit log.

| VMs and stacks | A new VM | A Kubernetes cluster |
|---|---|---|
| ![Stacks](docs/screenshots/stacks.png) | ![New VM](docs/screenshots/new-vm.png) | ![Cluster](docs/screenshots/cluster.png) |

## Requirements

- Linux on amd64 (an arm64 build of the app is included).
- Docker Engine from your distribution's packages or docker.com (not the
  snap), with your user in the `docker` group. After adding yourself to
  the group, log out and in again (or reboot).
- Hardware virtualization: a CPU that supports it (Intel VT-x or AMD-V
  on a PC), turned on in the BIOS/UEFI. Linux then provides `/dev/kvm`
  by itself (check with `ls /dev/kvm`). There is nothing to install for
  it: QEMU runs inside the containers, so packages such as qemu-kvm,
  libvirt or virt-manager are not needed. In a cloud VM, `/dev/kvm`
  exists only on bare-metal instances or instance types with nested
  virtualization.
- A web browser on the computer you work from: the dashboard and the VM
  consoles (noVNC) open in it. A server, or a remote host managed over
  SSH, needs none.

## Install

Every [release](https://github.com/milospavlovic-dev/GODockerHV/releases/latest)
has a ready-made installer package, in three formats with the same
contents. Download one:

| File | How to use it |
|---|---|
| `GODockerHV-Installation.tar.gz` | unpack with `tar xzf` (any Linux) |
| `GODockerHV-Installation.zip` | unpack with `unzip` or the file manager |
| `GODockerHV-Installation.7z` | unpack with `7z x` |
| `SHA256SUMS` | check the download: `sha256sum -c SHA256SUMS --ignore-missing` |

Each package holds the `Installation/` folder: `install.sh`, the program
for amd64 and arm64, and the image build files. The green **Code** button
gives the source code only, without the program, and `install.sh` then
stops with "Expected binary not found".

```
tar xzf GODockerHV-Installation.tar.gz
cd Installation
./install.sh
```

It explains the two modes, asks which one you want and which port to use
(default 7070). Upgrading is the same: download the new release and run
`./install.sh` again.

On first use, **Create** in the dashboard builds the hypervisor image on
that host.

### Build from source

Needs Go 1.24 or newer:

```
git clone https://github.com/milospavlovic-dev/GODockerHV.git
cd GODockerHV
make installation
cd Installation
./install.sh
```

`make installation` puts the binaries into the `Installation/` folder and
also packs it as `GODockerHV-Installation.tar.gz`. Copy either one to any
machine and run `./install.sh` there.

## Documentation

The [user manual](docs/manual/README.md) covers installing, the first VM,
cloud images, everyday work, snapshots, backups, networks, remote hosts,
autostart, server mode, containers and stacks, Kubernetes clusters and
troubleshooting.

## Security

The app controls Docker, so it can do anything root can do on the
machine. In server mode, never make its port reachable from the internet;
from outside, use a VPN. See [SECURITY.md](SECURITY.md) for how to report
a problem.

## How it was built

The idea goes back to August 2025: a set of small, separate tools I used
to run QEMU/KVM test VMs in Docker containers. In July 2026 they became
one desktop tool, **DockerHV**, in bash with a YAD interface. That is
where the core idea comes from: every VM is a QEMU/KVM process in its own
Docker container, built from one hypervisor image, with per-OS start
templates, a noVNC console and RDP. DockerHV was my own hands-on work,
with AI help on parts of it.

In December 2026 I rebuilt it in Go as a web application, working with
**Claude Code** (Anthropic) as the developer. I decided what to build and
how it should behave: the requirements, the architecture and the security
decisions. I reviewed each change and accepted or sent back each one, and
I tested every release on my own machines (a desktop and a homelab server,
real Windows and Linux VMs, k3s clusters). Claude Code wrote most of the
Go and JavaScript code.

Every release also went through code review: Claude Code's review and
**Qwen4**, running locally with llama.cpp, as a second reviewer. Each
finding was checked against the code before anything was changed.

## Contributing

Bug reports and ideas are welcome as issues. Code contributions are not
accepted for now, so the project keeps a single copyright holder and can
be offered under a commercial license as well (see below).

## License

Copyright (C) 2026 Milos Pavlovic

GODockerHV is free software, licensed under the
[GNU Affero General Public License v3.0 only](LICENSE) (AGPL-3.0-only).
You may use, study, change and share it. If you distribute a changed
version, or let others use it over a network, you must make your source
code available under the same license.

**Commercial license.** To build GODockerHV into a product without the
AGPL's obligations, a separate commercial license is available. Contact
me through my GitHub profile.
