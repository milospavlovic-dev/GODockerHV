# 3. Your first VM

Put the installer ISO (e.g. a Debian or Windows ISO) in a folder first;
that folder becomes the ISO files folder.

Click **New VM** in the host bar. The wizard has eight steps; **Back**
and **Next** move between them, and nothing is created until **Create**.

## 1. System

- **Host**: this machine or a remote host.
- **Install from**: **ISO file** (you run the installer, as below) or
  **Cloud image** (a ready Linux system, see [Cloud image](#cloud-image)).
- **Operating system**: **Linux** or **Windows**. It picks the
  QEMU template: Windows gets Hyper-V enlightenments and a local-time
  clock. Linux and Windows VMs have UEFI and a TPM 2.0.
- **VM name**: letters, digits, `_`, `.` and `-`, up to 64 characters,
  starting with a letter or digit. The name must be free on every host
  that answers, and no leftover folder of that name may exist.

## 2. Locations

- **Disks folder**: where each VM gets its own folder (disks, UEFI, TPM,
  `vm.json`, `vnc.pwd`).
- **ISO files folder**: where the wizard and **Modify** look for ISOs.

Both are asked once per host and reused for every VM made there. For a
remote host they are paths on that host. **Browse…** shows the host's
folders.

## 3. Media

Pick an ISO from the list and click **Add ISO**. Add a second one if you
need it (e.g. the VirtIO driver ISO for Windows).

## 4. Disk and 5. Extra disks

**Boot disk size (GB)**, 128 by default. Extra disks are optional: type a
size and click **Add disk**. Disks are qcow2 files and only take the
space actually written.

## 6. CPU / RAM

**Cores**, **Threads per core** and **RAM (GB)**. Defaults: 2 cores,
2 threads, 8 GB.

## 7. Ports

Host ports for **noVNC**, **native VNC**, **RDP** and **SSH**. Free ports
are suggested; keep them unless you need specific ones.

## 8. Confirm

A summary of everything. With **Launch now** ticked, the VM starts right
after **Create**.

## Installing the guest

1. Click **noVNC** in the VM's row: the console opens in a new tab and
   the installer is on screen.
2. Install the OS as on a physical machine.
3. When it's done, the ISO can stay attached. If the VM keeps booting
   the installer, stop it and remove the ISO in **Modify**.

The VM starts on the **Docker** network: internet through this machine,
console, RDP and SSH through its ports. For other networks, see
[Networks](07-networks.md).

### Windows guests

- Windows needs the VirtIO drivers to see the disk and network card: add
  the `virtio-win` ISO as a second ISO and load the driver from it during
  setup.
- For RDP, turn on Remote Desktop inside Windows, then connect to
  `127.0.0.1:<RDP port>` from this machine.
- The VM's clock starts at the local time of the host, as Windows expects;
  pick the same time zone in Windows. A VM made by an older version can be
  hours off after a start: **Modify** → **Save** puts it right. If you have set `RealTimeIsUniversal` in the
  registry of the guest because of that, delete that value first, or the
  clock will be off the other way.

### Linux guests

For SSH, install and enable the SSH server in the guest, then connect
with `ssh -p <SSH port> user@127.0.0.1`.

## Cloud image

With **Install from** → **Cloud image** there is no installer: the VM is
a ready-made Debian 13 or Ubuntu 24.04 that sets itself up on its first
start (cloud-init) and is ready in about a minute. Step 3 then asks:

- **Image**: if it isn't on the host yet, **Download** fetches it once (a
  few hundred MB) and checks it against the official checksum. **Download
  a newer one** refreshes it later.
- **User name**: your login in the guest (`dev` by default).
- **SSH public key**: pick one of your keys (`~/.ssh/*.pub` of the user
  the app runs as) or paste one. The SSH server is on, so
  `ssh -p <SSH port> dev@127.0.0.1` works right away.
- **Password** (optional, at least 8 characters): for the console.
  Without it, only the SSH key logs in. A key, a password or both: one
  is needed.
- **Network**: **Docker**, one of your networks (optionally with a
  **Static address on this network**, e.g. `10.77.0.11/24`), or
  **Local IP**: type the **IP address**, **Gateway** and **DNS server**
  (empty = the gateway), and cloud-init sets them in the guest, nothing to
  do by hand.

The boot disk is the image grown to **Boot disk size**. Cloud-image VMs
are also what [Kubernetes clusters](13-clusters.md) are made of.
