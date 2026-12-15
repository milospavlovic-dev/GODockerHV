# 5. Snapshots

A snapshot saves the state of the VM's boot disk at one moment, inside the
disk file itself. Take one before an update or a risky change; if it goes
wrong, go back to it.

A snapshot is not a backup: it lives in the same file on the same disk.
If that disk fails, the snapshots are lost with it. For that, see
[Backup and restore](06-backup.md).

**Snapshots** in the VM's row (the VM must be stopped):

- **Create**: type a name and click **Create**.
- **Restore**: puts the disk back the way it was. Everything written after
  that snapshot is lost; you are asked to confirm.
- **Delete**: removes the snapshot. The disk as it is now stays.

Snapshots cover the boot disk only, not extra disks.

Snapshots are kept inside the disk, so they are also in every backup,
and a restore brings them back.

In server mode operators can create and restore snapshots; only admins
can delete them.
