# 2. Installing and upgrading

## Requirements

- Linux, amd64 or arm64.
- Docker Engine, running, and your user able to use it (member of the
  `docker` group; log out and in again after adding yourself). Use
  Docker from your distribution's packages or docker.com, not the snap.
  The installer checks this but does not install Docker.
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
- `sudo`, once, during installation.

## Installing

Download `GODockerHV-Installation.tar.gz` (or the `.zip` or `.7z`) from
the project's **Releases** page on GitHub, not the green **Code** button:
that one has the source code without the program. Unpack it on the
machine and run the installer:

```
tar xzf GODockerHV-Installation.tar.gz
cd Installation
./install.sh
```

A copy of the `Installation/` folder made with `make installation` works
the same way.

It explains the two modes, asks which one you want, then asks for the
port (default 7070). The default install folder is `~/GODockerHV`.

For scripted installs, give everything on the command line:

```
./install.sh --desktop ~/GODockerHV 7070
./install.sh --service ~/GODockerHV 7070
```

What it does:

- copies the binary for this CPU, the image build files and the icon;
- **Desktop**: adds a launcher to the application menu;
- **Server**: adds the `godockerhv` systemd service, running as your user,
  and asks you to create the first admin if there is none;
- gives `docker.service` a 200 s stop timeout (one drop-in file, needs
  `sudo`), so guests have time to shut down when the machine does;
- switching modes removes the other one. Your VMs, `config.json` and
  users stay.

## The first start

1. Open the dashboard:
   - Desktop: start **GODockerHV** from the application menu; it opens a
     browser tab;
   - Server: go to `https://<machine>:7070` and log in. The browser warns
     about the self-signed certificate the first time
     (see [Server mode](10-server-mode.md#https)).
2. The VMs run in the `debian13-hypervisor` Docker image, built on this
   host. If it isn't there yet, click **Create** in the host bar. The
   build downloads packages and takes a few minutes; its log is shown
   while it runs.

## Upgrading

Run the new package's `./install.sh`. It offers the mode and port already
installed, so an upgrade is Enter, Enter. Running VMs are not touched.

After an upgrade, a VM's **Modify** button may carry a **!**: that VM
still uses an older setting or image. Stop it and click **Modify** →
**Save** to move it over; hover over the button to see what changes.

**Rebuild** in the host bar rebuilds the image with current Debian
packages. Existing VMs keep the old image until you **Modify** → **Save**
each one (stopped).

## Uninstalling

- Desktop: delete the install folder and
  `~/.local/share/applications/godockerhv.desktop`.
- Server: `sudo systemctl disable --now godockerhv`, delete
  `/etc/systemd/system/godockerhv.service`, then the install folder.
- The helper containers `godockerhv-netd`, `godockerhv-autostart` and
  `godockerhv-backup` (if present): `docker rm -f <name>`.

The VMs' folders stay in the disks folder until you delete them.
