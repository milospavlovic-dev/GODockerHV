# 8. Remote hosts

One dashboard can manage VMs on several machines. Each host gets its own
section with its own host bar.

## What a remote host needs

- Docker Engine, running.
- An SSH login whose user can use Docker (member of the `docker` group).
- Hardware virtualization (`/dev/kvm`), the same as on this machine (see
  [Requirements](02-install.md#requirements)). No browser is needed there.

GODockerHV itself is optional on the remote host. Without it you can
create, start, stop, modify, snapshot and back up VMs there. With it, you
also get:

- the **Local IP** network;
- **Autostart** in a set order with delays;
- **scheduled backups**;
- the same disks, ISO and VM folders as that host's own dashboard, so
  both work on the same VMs;
- **Local network** for its VMs (chosen in its own dashboard).

Stacks (see [Containers and stacks](12-stacks.md)) need `docker compose`
on the host, not GODockerHV.

The host bar shows `GODockerHV v…` for the version installed on that
host, highlighted if it differs from this app, or `no GODockerHV`.

## Adding a host

**Add/Remove Hosts** in the top bar:

1. **host name**: any name for the dashboard, e.g. `labserver`.
2. **user@host**: as you would type it for `ssh`, e.g. `admin@192.168.1.20`
   or a host alias from your `~/.ssh/config`. For SSH on another port
   than 22, make an alias with a `Port` line in `~/.ssh/config` and use
   that.
3. **password**: leave it empty to use your SSH keys (recommended).
4. **Add new host**, then **Test connection**.

**Delete** removes the host from the dashboard only. Its VMs keep running
and nothing on it is deleted.

### With an SSH key (recommended)

The app runs `ssh` the same way you would, with your own `~/.ssh/config`,
keys and `known_hosts`. If `ssh user@host` works in a terminal without
asking anything, it works here too.

### With a password

For a freshly installed host with no key set up yet.

- The password is stored in `nodes.json` next to `config.json`, readable
  only by you.
- On the first connection the host's SSH key is remembered (in
  `ssh_known_hosts` next to `config.json`). From then on, a different key
  is refused **before** the password is sent:

  ```
  the SSH host key of 192.168.1.20:22 has changed (it is now SHA256:…), so the password was not sent: something may be posing as that host. If the host was reinstalled, remove it in Hosts and add it again
  ```

- If the host was really reinstalled, **Delete** it in **Add/Remove
  Hosts** and add it again; that also forgets its old key.

Set up an SSH key as soon as you can (`ssh-copy-id user@host`), then
remove the password.

## Ports on a remote host

A remote VM's ports (noVNC, VNC, RDP, SSH) listen on all of that host's
addresses, since there's no other way to reach them from here. Keep that
host behind a firewall you trust.

## When a host doesn't answer

Its section shows the error; the other hosts work as usual. Checks that
need every host (a free VM name, a VM's twin already running) skip hosts
that don't answer.
