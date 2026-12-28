# 11. Troubleshooting

Start with the logs:

- one VM: the log button in its row;
- server mode: `journalctl -u godockerhv`;
- desktop mode: close the dashboard tab, start `dockerhv` from the install
  folder in a terminal and repeat what went wrong; the messages appear
  there;
- the helpers: `docker logs godockerhv-netd` (Local IP),
  `docker logs godockerhv-autostart`, `docker logs godockerhv-backup`.

## The app

**`install.sh`: "Expected binary not found".**
The folder came from the source code (the green **Code** button on
GitHub), which has no program in it. Download
`GODockerHV-Installation.tar.gz` from **Releases** instead, or build it
with `make installation`.

**`permission denied` on the Docker socket right after installing Docker.**
Your user was just added to the `docker` group; that takes effect after
logging out and in again (or a reboot).

**The dashboard shows a Docker error instead of the VMs.**
Docker isn't installed, isn't running, or your user isn't in the `docker`
group. Check with `docker info`. After adding yourself to the group, log
out and in again.

**`this desktop app only answers to 127.0.0.1 or localhost`**
The desktop app was opened by another name or address. Use
`http://127.0.0.1:7070`. To reach it from other machines, install server
mode.

**The browser warns about the certificate (server mode).**
Expected with the self-signed certificate; see
[HTTPS](10-server-mode.md#https) to check its fingerprint.

**Logged out without clicking Log out (server mode).**
The session ended after 1 h without activity or 4 h after logging in,
the service restarted, or your password was changed.

## VMs

**A VM doesn't start.**
Open its log. Common causes:

- the `debian13-hypervisor` image is missing: **Create** in the host bar;
- `/dev/kvm` is missing: turn on virtualization (VT-x/AMD-V) in the BIOS;
- an ISO was moved or deleted: remove it in **Modify**;
- a host port is taken by another program: pick another one in the
  wizard, or stop that program.

**`DEB01 with the same IP address 192.168.1.50 is running on server. Shut it down first`**
A VM with the same identity is running (usually the original of a
restored copy). Stop one of them. See
[Backup and restore](06-backup.md#restore-another-name-another-host).

**`DEB01 is busy: a backup by … is running since …`**
A backup or restore of that VM is running. Wait for it; the **Backups**
dialog shows its progress.

**`a VM named DEB01 already exists on server: choose another name`**
The name is taken on one of the hosts, or a folder of that name is left
in the disks folder (e.g. after **Delete** without deleting files): use
**Recover**, or another name.

**The console asks for a password.**
Click the VM's **VNC** port number to see its password. A VM made before
VNC passwords existed has none: stop it, then **Modify** → **Save**.

**A VM is missing from the table, but its folder is still there.**
Its container was removed (e.g. **Delete** without its files, or Docker was
reinstalled). **Recover** in the host bar.

## Networks

**Local IP is refused.**
The message says why: the address isn't in one of the host's networks,
another VM uses it, or something on the network already answers at it.
On a remote host, Local IP also needs GODockerHV installed there.

**A cluster's or listener's address works only from the VMs.**
The host doesn't know an address that moves between VMs until you add it;
see [Shared addresses](07-networks.md#shared-addresses).

**A Local IP guest can't reach anything.**
In the guest, check the static address, netmask, gateway and DNS on the
card with the MAC the dialog showed. The 10.0.2.x card must have **no
gateway**. On the host: `docker logs godockerhv-netd`.

**Local network isn't offered.**
It needs a wired connection on this machine; Wi-Fi can't carry a second
MAC address.

## Backups

**`backup folder … can't be written: … refuses root`**
An NFS share exported with `root_squash`. Export it with `no_root_squash`.

**`backup folder … is on the system disk now, but was not when it was set: is the share or disk mounted?`**
The share or disk isn't mounted. Mount it and try again.

**A scheduled backup says missed.**
The host was off, or Docker wasn't running, at that time. Missed times
are not made up.

**A restore was interrupted.**
Run the same restore again; it finishes or undoes the interrupted one.

## Remote hosts

**`the SSH host key of … has changed …, so the password was not sent`**
The host answers with a different key than the first time. If you
reinstalled it, **Delete** it in **Add/Remove Hosts** and add it again.
If you didn't, find out why before you do: someone may be posing as that
host.

**A host doesn't answer.**
**Test connection** in **Add/Remove Hosts** shows the error. Check that
`ssh user@host docker info` works in a terminal.
