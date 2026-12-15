# Installing GODockerHV on another machine

This folder is self-contained — copy the whole `Installation/` folder to the
target machine (USB stick, `scp`, whatever) and run:

```
./install.sh
```

It explains the two modes and asks which one you want, then the port
(default `7070`). Reinstalling offers the mode and port already installed,
so an upgrade is `./install.sh` and Enter, Enter.

- **1) Desktop** — for the machine you sit at. Starts from the application
  menu, listens on 127.0.0.1 only, no login, stops when you close its
  browser tab (VMs keep running). Can manage VMs on other machines too.
- **2) Server** — for a machine other people use over the network. Runs
  under systemd as the current user and starts with the machine; HTTPS
  (self-signed certificate, made on first start) with a login: admins do
  everything, operators only start/stop VMs and use their consoles. Keeps
  an audit log (`audit.log` next to `config.json`, shown by the Audit
  button). Asks for the first admin if there is none. Users are managed
  with `dockerhv user add|passwd|del|list`; logs with
  `journalctl -u godockerhv`. It controls Docker, so it is effectively root
  on the machine: never make its port reachable from the internet; from
  outside, use a VPN.

Only one mode can be installed on a machine: choosing the other one
removes the first (the launcher, or the systemd service). Your VMs,
`config.json` and users stay.

Both modes ask for `sudo` once, to give `docker.service` a 200 s stop
timeout so guests can shut down with the machine.

For scripted installs, skip the questions:

```
./install.sh --desktop /opt/godockerhv 8080
./install.sh --service $HOME/GODockerHV 7070
```

## What's in here

- `TESTING.md` — for testers: where to test, what to try, how to report
  a problem, known problems.
- `dockerhv-linux-amd64` / `dockerhv-linux-arm64` — pre-built binaries (made
  by `make installation` in the project root; not kept in git) for
  the two common Linux CPU architectures. `install.sh` auto-detects which
  one this machine needs (`uname -m`) and copies only that one in as
  `dockerhv`. If your target is a different architecture entirely (rare —
  e.g. 32-bit ARM), you'll need the Go 1.24+ toolchain and to build from
  source instead (`go build -o dockerhv ./cmd/dockerhv` from the project's
  root, not from this folder).
- `templates/Dockerfile` — the build recipe for the `debian13-hypervisor`
  Docker image. The app reads this at runtime (Create/Rebuild buttons), so
  it has to ship alongside the binary — it's not compiled in.
- `icon.svg` — app icon for the desktop launcher.
- `install.sh` — copies everything above into your chosen install
  directory, writes a `.desktop` launcher with the *correct* paths for
  wherever you installed it (not wherever it was built), and checks whether
  Docker is present so you know immediately if something's missing,
  instead of finding out the first time you click a button.

## Requirements on the target machine

See `DEPENDENCIES.md` — in short: Docker Engine (hard requirement, checked
by `install.sh` and again by the app itself on every launch), and a web
browser (you already have one). For RDP, connect with any RDP client you
already have (e.g. Remmina) to `127.0.0.1:<port>` — the app doesn't launch
one for you. Each VM also publishes a plain VNC port (the "VNC" column,
separate from the browser-based "noVNC" one) — connecting a native client
like TigerVNC there skips the noVNC/websocket layer and feels noticeably
snappier.

## What install.sh does NOT do

It doesn't install Docker for you (too system-specific/risky to automate
blindly) — it just tells you clearly if Docker's missing or unreachable,
with a link to the official install docs. It also doesn't touch any
existing DockerHV (bash/yad) installation — this is a fully independent
app, safe to install side-by-side.
