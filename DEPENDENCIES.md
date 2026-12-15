# GODockerHV — Dependencies

## Host system (required for `dockerhv` to run)

| Tool | Used for | Debian package | If missing |
|---|---|---|---|
| `docker` (daemon) | running/managing VM containers via the Docker Engine API | `docker-ce` (daemon running) | App serves an in-browser error page with an install link instead of crashing silently |
| a web browser | the entire UI (dashboard, wizard, dialogs) | any (Firefox/Chromium etc., already installed on a desktop system) | Nothing to look at — the app is a local web server |

## Host system (optional — degrades gracefully if missing)

| Tool | Used for | Debian package | If missing |
|---|---|---|---|
| `xdg-open` | auto-opening the dashboard in the default browser on startup | `xdg-utils` | App still starts and listens normally; you just have to open the printed URL yourself |

The app itself never launches an RDP client — it only publishes the guest's RDP port to the host (shown in the VM table). Connect with any RDP client you already have installed (e.g. Remmina), pointing it at `127.0.0.1:<that port>`.

Notably **not** needed anymore (all replaced by the Go binary itself, `net/http`, and the Docker SDK): `yad`, `envsubst`, `gettext-base`, `ss`/`iproute2`, `x-terminal-emulator`, `librsvg2-common`.

## Build-time only (not needed to run the compiled binary)

| Tool | Used for |
|---|---|
| Go 1.24+ toolchain | compiling `dockerhv` from source (`go build ./cmd/dockerhv`) |

The compiled `dockerhv` binary is self-contained (Go static binary + embedded templates/static assets via `go:embed`) — nothing else needs to be installed to run it once built, aside from the host dependencies above.

## Inside the Docker image (`templates/Dockerfile` — not needed on the host)

Base: `debian:13-slim`

Packages: `qemu-system-x86`, `qemu-utils` (also used for snapshot management via a throwaway container), `ovmf`, `swtpm`, `swtpm-tools`, `novnc`, `python3`, `iproute2` (bridges the macvlan interface to the QEMU tap for "Local network" VMs)
