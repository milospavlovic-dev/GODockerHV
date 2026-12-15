# 6. Backup and restore

A backup is the whole VM folder packed into one file:

- the disks, including their snapshots;
- UEFI variables, TPM state, settings and VNC password.

A restore brings the VM back exactly as it was. Its MAC and IP
addresses, network and UUID never change, so software licensed to them
keeps working.

## The backup folder

Each host has one backup folder, set in **Backups** (any VM on that
host):

1. Type the path or pick it with **Browse…**. It may be another disk, a
   USB disk, or an NFS/SMB share mounted on the host.
2. Click **Set folder**.

GODockerHV never mounts anything itself: mount the share on the host
(e.g. in `/etc/fstab`) first.

**Set folder** writes a test file, reads it back and deletes it. Backups
are written by a container running as root, so an NFS share exported with
`root_squash` is refused right away, not at 2 a.m. Export it with
`no_root_squash`.

Warnings in the dialog:

- the backup folder is on the same disk as the VMs: if that disk fails,
  the VMs and their backups are lost together;
- less free space than the VM's size.

If a share isn't mounted when a backup starts, its path is an empty folder
on the system disk. The backup is then refused instead of filling the
system disk.

Files are stored as `<backup folder>/<host>/<VM>/<VM>_<date>_<time>.tar.zst`,
with a `.json` note next to each. The archive opens anywhere with
`tar --zstd -xf`, without GODockerHV. Archives are readable by root only,
since they hold TPM keys and the VNC password.

## Backup now

**Backups** → **Backup now**. A running VM must be shut down for the
backup: you are asked first, and it starts again when the backup is done.
A copy of a disk being written to would be damaged, so GODockerHV never
does that.

The dialog shows the progress. You can close it; the backup runs on the
host either way.

Backups made with **Backup now** are never deleted automatically.

## Scheduled backups

**Backups** → **Scheduled backups**:

- **Host: at** a time, on the days you tick, then **Save schedule**. This
  is per host, in the host's own time zone. **Turn off** stops the
  schedule; existing backups stay.
- Per VM: **Include this VM**, **May shut it down for the backup**
  (otherwise a running VM is skipped), **Keep** the newest N scheduled
  backups (7 by default), then **Save**.

Scheduled backups run on the host itself, in the `godockerhv-backup`
container, also when the app is closed. VMs are backed up one at a time.
A VM that was shut down for its backup starts again right after.

Old scheduled backups are deleted only after a new one succeeded, so a
run of failures never deletes the last good ones.

A time missed because the host was off is not made up later: it would
shut VMs down in the middle of the day. The dialog shows the VM's last
scheduled backup:

- OK (with its size), failed, skipped (e.g. the VM was running and may
  not be shut down) or missed, with the reason;
- a failed scheduled backup turns the VM's **Backups** button red, and the
  host bar shows a warning.

## Restore over the VM

**Backups** → **Restore** next to a backup (the VM must be stopped):

1. Type the VM's name to confirm.
2. Choose **Back up first (recommended)**, so the restore can be undone,
   or **Restore without**.

The archive's checksum and the free space are checked first, then it is
unpacked next to the VM, and only then swapped in. If anything fails, the
VM is left as it was. If a restore is interrupted (power loss, a killed
app), run the same restore again.

## Restore… (another name, another host)

**Restore…** in a host bar restores a backup as a VM on that host.

1. The dialog lists the backups in the host's backup folder, including
   those of other hosts writing to the same share. **Browse…** picks any
   other folder: a USB disk, archives copied by hand.
2. Pick a backup and give its **Name on this host**. A free name is
   suggested; the original name only if no VM has it.
3. **Restore**.

Use it to:

- **move a VM to another host**: tick **Once restored, shut the original
  down and turn off its autostart**. The original is never deleted;
  delete it yourself once the copy works;
- **bring back a VM whose host died**;
- **bring back a deleted VM**.

The restored VM keeps the original's MAC, IP addresses and UUID, also
under another name. So it can't run while the original runs: **Start**
refuses it.

What the target host doesn't have is left out and listed in the result:

- a network: choose one before starting;
- ISO files;
- host ports that are taken: new ones are chosen.

The restored VM doesn't start with the host until you turn
[autostart](09-autostart.md) on.

Hosts that don't answer are not checked for a VM with the same name or
identity.

**Delete** next to a backup in this list deletes it, also for a VM that no
longer exists.

## Who may do what (server mode)

| | Operator | Admin |
|---|---|---|
| See backups and their status | ✔ | ✔ |
| Backup now | ✘ | ✔ |
| Restore, Restore… | ✘ | ✔ |
| Delete a backup | ✘ | ✔ |
| Schedule, Keep, backup folder | ✘ | ✔ |
