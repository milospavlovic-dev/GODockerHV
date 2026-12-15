# 10. Server mode: users, roles, audit, HTTPS

Server mode is for a machine that other people use over the network. It
is installed with `./install.sh --service` (see
[Installing](02-install.md)) and runs as the `godockerhv` systemd service,
as the user who installed it.

The app controls Docker, so it can do anything root can do on the
machine. Never make its port reachable from the internet (no port
forward on the router); from outside, use a VPN.

## Users

An admin manages users in the dashboard: **Users** in the top bar.

- **Add user**: a name, a role and a password (at least 8 characters).
- **Change role**, **Reset password** and **Delete** on each other user.
  You can't change your own role or delete yourself; another admin can.
- Every change asks for your own password once more (**Your password, to
  confirm**).
- A new role takes effect at once, also in open sessions. **Reset
  password** and **Delete** end that user's sessions.

Anyone changes their own password by clicking their name at the top
right: **Current password** and the new one twice. Their other sessions
end; this one stays logged in.

The same can be done on the server, in a terminal, from the install
folder. This still works when every admin is locked out:

```
./dockerhv user add <name> --role admin
./dockerhv user add <name> --role operator
./dockerhv user passwd <name>
./dockerhv user del <name>
./dockerhv user list
```

- The password is always typed in, never given on the command line.
- Changes take effect at once, without a restart.
- `user passwd` ends that user's open sessions; so does `user del`.
- The last admin can't be deleted.
- Users are kept in `users.json` next to `config.json`, with bcrypt
  hashes, readable only by the service's user.
- The installer creates the first admin. The service doesn't start
  without at least one.

## Roles

| | Operator | Admin |
|---|---|---|
| See VMs, hosts, networks, backups | ✔ | ✔ |
| Start, Stop, Force stop | ✔ | ✔ |
| Console (noVNC), VNC password, Log | ✔ | ✔ |
| Create and restore snapshots | ✔ | ✔ |
| Delete snapshots | ✘ | ✔ |
| New VM, Modify, Delete, Recover | ✘ | ✔ |
| Network, Autostart | ✘ | ✔ |
| Backup now, Restore, backup settings | ✘ | ✔ |
| Hosts, image, Clean, Audit, Users | ✘ | ✔ |
| Stacks: Start, Stop, Restart, Update, Rollback, Log | ✔ | ✔ |
| Stacks: folder, New, Edit, Deploy, Take down, Delete; other containers | ✘ | ✔ |
| Clusters: see them and their state | ✔ | ✔ |
| Clusters: everything else, incl. kubeconfig | ✘ | ✔ |
| Change own password | ✔ | ✔ |

Buttons a user may not use are hidden or disabled.

## Logging in

- A session ends after 1 h without activity, and at the latest 4 h after
  logging in. An open dashboard tab that only refreshes itself doesn't
  count as activity.
- **Log out** in the top bar ends it at once.
- Restarting the service logs everyone out.
- After 5 wrong passwords for the same name or from the same address,
  each further attempt waits longer: 1 s, 2 s, 4 s… up to 5 minutes.

## Audit

**Audit** (admins) shows who did what, from where, and whether it worked:
logins, logouts, refused attempts and every change, newest first (last
2000). **Failed only** shows only what failed or was refused.

The log is `audit.log` next to `config.json`, rotated at 5 MB. Each entry
also goes to the system journal:

```
journalctl -u godockerhv
```

## HTTPS

On its first start the service makes a self-signed certificate (in
`tls/` next to `config.json`) for the machine's name and all its
addresses. Browsers warn about it the first time.

To check it's really your server, compare the certificate's SHA-256
fingerprint in the browser with the one the service logged:

```
journalctl -u godockerhv | grep SHA-256
```

To use your own certificate (e.g. from an internal CA), add
`--tls-cert <file> --tls-key <file>` to `ExecStart` in
`/etc/systemd/system/godockerhv.service`, then
`sudo systemctl daemon-reload && sudo systemctl restart godockerhv`.
Reinstalling rewrites that file, so add them again after an upgrade.

## Service commands

```
sudo systemctl status godockerhv
sudo systemctl restart godockerhv
journalctl -u godockerhv -f
```

Restarting the service doesn't stop the VMs.
