# Testing GODockerHV

Thank you for testing. This page tells you where to test, what to try,
and how to tell us what went wrong. Installing is described in
`README.md` in this folder.

## Before you start: where to test

Use a machine and disks where nothing important can be lost.

- GODockerHV controls Docker, so it can do anything root can do on
  the machine.
- The "Local IP" network adds routes and firewall rules on the host.
- **Delete** with "Also permanently delete VM files and disk image" and
  **Clean** remove files for good.
- Don't point the disks folder or the backup folder at data you care
  about.

In **Server** mode, don't make the port reachable from the internet.

## Check that it works

1. Run `./install.sh` and choose a mode: **Desktop** (no login) or
   **Server** (HTTPS and login).
2. Open the dashboard. Desktop mode opens from the application menu.
   Server mode is at `https://<machine>:7070`; the certificate is
   self-signed, so your browser will warn you the first time.
3. The host bar shows `GODockerHV v…`: that is the version to put in your
   reports.
4. If the image doesn't exist yet, click **Create** in the host bar and
   wait for the build to finish.

## What to try

Tick off what you tried; "it worked" is useful to hear too.

- [ ] **New VM** from an ISO (Linux, Windows): the wizard, then install
      the guest OS.
- [ ] **noVNC** console in the browser. Click the **VNC** port number to
      see the VNC password, then connect with a VNC client (e.g. Remmina).
- [ ] **RDP** and **SSH** to the guest on the ports shown in the table.
- [ ] **Start**, **Stop** (the guest shuts down by itself) and
      **Force stop**.
- [ ] **Modify**: change cores, RAM, disks, then start again.
- [ ] **Snapshots**: create one, change something in the guest, restore
      the snapshot.
- [ ] **Backups**: **Backup now**, then a schedule (**Save schedule**),
      then **Restore** a backup over the VM.
- [ ] **Restore…** in the host bar: restore a backup under another name,
      or on another host.
- [ ] **Delete** without deleting files, then bring the VM back with
      **Recover**.
- [ ] **Networks**: switch a VM between Docker, Local network and Local
      IP. Make your own network for two VMs and check that they see each
      other. Look at **Network map**.
- [ ] **Autostart**: tick it, restart the machine, and check that the VM
      came up.
- [ ] **Add/Remove Hosts**: manage a second machine over SSH, with a key
      or with a password.
- [ ] **Server mode** only: two users at once, an admin and an operator.
      The operator may only start and stop VMs and use their consoles.
      Look at **Audit**.

## Reporting a problem

Please include:

1. **What you did**, step by step.
2. **What you expected** to happen.
3. **What happened instead**, with the exact error message.
4. **A screenshot**, if anything on screen looks wrong.
5. **The version** from the host bar (`GODockerHV v…`), the Linux
   distribution and whether it's Desktop or Server mode.
6. **Logs:**
   - for one VM: the log button in its row (**Copy** in that window);
   - Server mode: `journalctl -u godockerhv --since "1 hour ago"`;
   - Desktop mode: close the dashboard tab, start
     `dockerhv` from the install folder in a terminal (by default
     `~/GODockerHV/dockerhv`), and repeat what went wrong;
     the messages appear in that terminal.

Before you send logs, remove anything private from them. Never send
`config.json`, `users.json`, `nodes.json` or `vnc.pwd`: they contain
passwords and keys.

## Known problems

No need to report these; we know about them.

- A noVNC console tab that you close may leave its connection open on
  the host. Many open and closed consoles add up until the app restarts.
- A VM made by a version from before VNC passwords has no `vnc.pwd`, so
  the console asks for a password. Fix: stop the VM, then
  **Modify → Save**.
