# 4. Everyday work

## Start, Stop, Force stop

The three buttons at the start of the actions:

- **Start** starts the VM.
- **Stop** presses the guest's power button (ACPI), so the guest shuts
  itself down; it gets about three minutes. A guest that hasn't shut down
  by then (e.g. stuck in a dialog) is stopped like **Force stop**.
- **Force stop** quits the VM at once, like pulling the plug. Use it only
  when **Stop** doesn't work.

When the host or Docker shuts down, every guest also gets time to shut
down by itself.

**Start** refuses a VM whose twin is already running: a VM with the same
Local IP address, or the same MAC on the local network, on any host that
answers. This happens with a VM restored under another name (see
[Backup and restore](06-backup.md)). Stop the other one first.

## Console

- **noVNC** opens the VM's screen in a new browser tab. The VNC password
  is filled in for you.
- For a VNC client (Remmina, TigerVNC…), connect to the port in the
  **VNC** column. Click that port number to see the VM's VNC password;
  **Copy** copies it.
- Each VM has its own random VNC password, made when the VM is created.

In server mode the noVNC console goes through the app, behind the same
login and HTTPS, so it works from any machine that can open the
dashboard. The VNC, RDP and SSH ports stay on the server's `127.0.0.1`:
from another machine, reach the VM through its own address (see
[Local IP](07-networks.md#local-ip)) or an SSH tunnel.

## Log

The log button in the VM's row shows the last 500 lines of the VM's
start script and QEMU output, refreshed every 3 s. Look here first when
a VM doesn't start. **Copy** copies it. **Modify** → **Save** starts a
new log.

## Modify

**Modify** (the VM must be stopped):

- **OS type**: **Linux** or **Windows**. The disk and TPM stay.
- **Cores**, **Threads per core**, **RAM (GB)**.
- **ISO / CD-ROM drives**: add with **Add ISO**, remove from the list.
- **Extra disks**: add with **Add disk**. Removing a disk from the list
  detaches it but does not delete its file.

**Save** rebuilds the VM's container from its settings. The disks, UEFI,
TPM, VNC password, MAC and UUID stay as they were.

A **!** on the **Modify** button means the VM still uses an older image
or setting; **Modify** → **Save** moves it over.

## Delete

**Delete** removes the VM's container. Its folder (disks and settings)
stays unless you tick **Also permanently delete VM files and disk
image**. Without that box, the VM can be brought back with **Recover**.

A deleted VM's backups are not deleted; see
[Backup and restore](06-backup.md).

## Recover

**Recover** in the host bar is enabled when this host has VM folders
without a container: after **Delete** without deleting files, or after
Docker was reinstalled. **Recreate** rebuilds the
container from the VM's saved settings; the disk is never touched.

## Clean

**Clean** removes stopped containers that are not a VM or part of a
stack, images without a name (`<none>`) and the build cache. It shows
what is there first, and the space it freed afterwards. VMs, stacks,
GODockerHV's own helpers, the `debian13-hypervisor` image and the images
kept for a stack's **Rollback** are never touched.

Tick **Also remove the images no container uses** to free more; an image
of a stack that is down is pulled again at its next Deploy.

## A VM is busy

While a backup or restore of a VM runs, **Start**, **Modify**, network
changes, snapshots and **Delete** of that VM are refused:

```
DEB01 is busy: a backup by the host's scheduled backups is running since 2026-12-06 02:00
```

This lasts only as long as the job: if the app or the helper doing it
stops, the VM is free again at once.
