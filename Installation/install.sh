#!/bin/bash
# Installs GODockerHV onto this machine.
#
# What this does, step by step (worth reading once, even if you never touch
# it again):
#   1. Figures out this machine's CPU architecture, so it copies the right
#      pre-built binary (amd64 vs arm64) instead of a random one.
#   2. Copies the binary + templates/ (Dockerfile build context) + icon
#      into an install directory of your choice.
#   3. Writes a .desktop launcher with paths pointing at THAT install
#      directory (not wherever it happened to be built) and registers it
#      with the desktop menu.
#   4. Checks whether Docker is actually reachable, and tells you clearly
#      if it isn't instead of installing something that silently can't run.
#
# Usage: ./install.sh [--desktop|--service] [install-directory] [port]
#   Without --desktop/--service it explains both modes and asks which one
#   (in a terminal; without one it installs the desktop mode).
#   default install directory: where it is installed now, else
#   $HOME/GODockerHV
#   default port: 7070 (asked interactively if not given and a terminal is
#   attached; pass it explicitly for unattended installs)
#   --desktop: the app for the machine you sit at (launcher, 127.0.0.1,
#   no login).
#   --service: install as a network service (HTTPS + login) run by systemd
#   as the current user, instead of the desktop launcher. Needs sudo for
#   the systemd unit, and creates the first admin if there is none yet.
#   Switching modes removes the other one (they can't both run here).
#
# Both modes also give docker.service a 200 s stop timeout (sudo, one
# drop-in file): a VM gets up to 180 s to shut its guest down, and
# systemd's default 90 s would kill Docker, and every VM with it, first
# when the machine itself shuts down.

set -e

SERVICE=
ARGS=()
for a in "$@"; do
  case "$a" in
    --service) SERVICE=1 ;;
    --desktop) SERVICE=0 ;;
    *) ARGS+=("$a") ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_DIR="${ARGS[0]:-}"
PORT="${ARGS[1]:-}"
DESKTOP_FILE="$HOME/.local/share/applications/godockerhv.desktop"
UNIT=/etc/systemd/system/godockerhv.service

if [ -z "$SERVICE" ] && [ -t 0 ]; then
  CURRENT=
  [ -f "$DESKTOP_FILE" ] && CURRENT=1
  [ -f "$UNIT" ] && CURRENT=2
  cat <<'MODES'

GODockerHV can be installed in one of two modes:

  1) Desktop: for the machine you sit at
     - Starts from your application menu and opens in the browser on
       this machine only (127.0.0.1); nobody else can reach it.
     - No login and no password.
     - Stops when you close its browser tab; VMs keep running anyway.
     - Can also manage VMs on other machines (over SSH).

  2) Server: for a machine other people use over the network
     - Runs all the time as a system service and starts with the machine.
     - Reachable from your network over HTTPS (self-signed certificate),
       with a login: admins can do everything, operators only start and
       stop VMs and use their consoles.
     - Keeps an audit log: who did what, from where, and whether it worked.
     - Asks you to create the first admin.
     - It controls Docker, so it is effectively root on this machine:
       never make its port reachable from the internet (no port forward on
       the router); from outside, use a VPN.

Both modes ask for sudo once, so VMs get time to shut down with the
machine. Only one mode can be installed on a machine; switching removes
the other one.
MODES
  while true; do
    if [ -n "$CURRENT" ]; then
      read -r -p "Mode, 1 or 2 [$CURRENT, as installed now]: " MODE
      MODE="${MODE:-$CURRENT}"
    else
      read -r -p "Mode, 1 or 2: " MODE
    fi
    case "$MODE" in
      1) SERVICE=0; break ;;
      2) SERVICE=1; break ;;
    esac
  done
  echo ""
fi
SERVICE="${SERVICE:-0}"

# Re-installing without a folder given: the one it is in now, or the
# settings next to the old program would seem to be gone.
if [ -z "$INSTALL_DIR" ]; then
  INSTALL_DIR="$HOME/GODockerHV"
  for f in "$DESKTOP_FILE" "$UNIT"; do
    [ -f "$f" ] || continue
    EXISTING_DIR="$(sed -n 's/^Exec\(Start\)\{0,1\}=\(.*\)\/dockerhv --.*/\2/p' "$f" | head -1)"
    [ -d "$EXISTING_DIR" ] && INSTALL_DIR="$EXISTING_DIR"
  done
fi
# The launcher and the service need a full path, and take it unquoted.
INSTALL_DIR="$(realpath -m -- "$INSTALL_DIR")"
case "$INSTALL_DIR" in
  *[[:space:]\"\'\\%\$\`]*)
    echo "The install folder can't have spaces, quotes or any of \\ % \$ \` in its path: $INSTALL_DIR"
    exit 1
    ;;
esac

# Re-installing over an existing launcher? Suggest its current port instead
# of always resetting back to 7070.
DEFAULT_PORT=7070
for f in "$DESKTOP_FILE" "$UNIT"; do
  if [ -z "$PORT" ] && [ -f "$f" ]; then
    EXISTING_PORT="$(sed -n 's/.*--port \([0-9][0-9]*\).*/\1/p' "$f")"
    [ -n "$EXISTING_PORT" ] && DEFAULT_PORT="$EXISTING_PORT"
  fi
done

if [ -z "$PORT" ] && [ -t 0 ]; then
  read -r -p "Dashboard port [$DEFAULT_PORT]: " PORT
fi
PORT="${PORT:-$DEFAULT_PORT}"

if ! [[ "$PORT" =~ ^[0-9]+$ ]] || [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  echo "Invalid port '$PORT' — must be a number between 1 and 65535."
  exit 1
fi

echo "==> Detecting CPU architecture..."
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64)  BINARY="dockerhv-linux-amd64" ;;
  aarch64) BINARY="dockerhv-linux-arm64" ;;
  *)
    echo "No pre-built binary for architecture '$ARCH'."
    echo "Build one yourself: install Go 1.24+, then from the GODockerHV source:"
    echo "  go build -o dockerhv ./cmd/dockerhv"
    exit 1
    ;;
esac
echo "    $ARCH -> $BINARY"

if [ ! -f "$SCRIPT_DIR/$BINARY" ]; then
  echo "Expected binary not found: $SCRIPT_DIR/$BINARY"
  exit 1
fi

echo "==> Installing to $INSTALL_DIR..."
mkdir -p "$INSTALL_DIR/templates"
# rm before cp, not cp over it in place: if a previous dockerhv is still
# running (e.g. auto-shutdown hasn't kicked in yet), overwriting its inode
# directly fails with "Text file busy". Unlinking first is safe — the
# running process keeps using the old inode via its open fd until it exits,
# while this creates a fresh file for the new binary.
rm -f "$INSTALL_DIR/dockerhv"
cp "$SCRIPT_DIR/$BINARY" "$INSTALL_DIR/dockerhv"
chmod +x "$INSTALL_DIR/dockerhv"
cp "$SCRIPT_DIR/templates/Dockerfile" "$INSTALL_DIR/templates/Dockerfile"
cp "$SCRIPT_DIR/icon.svg" "$INSTALL_DIR/icon.svg"

DROPIN=/etc/systemd/system/docker.service.d/godockerhv-stop-timeout.conf
echo "==> Writing $DROPIN (sudo): guests get time to shut down with the host..."
if printf '%s\n' \
    "# Written by GODockerHV's install.sh: VM containers stop within 180 s" \
    "# (the guest shuts down first); dockerd waits that + 5 s on shutdown." \
    "[Service]" \
    "TimeoutStopSec=200" | { sudo mkdir -p "$(dirname "$DROPIN")" && sudo tee "$DROPIN" >/dev/null; } \
  && sudo systemctl daemon-reload; then
  echo "    docker.service stop timeout: $(systemctl show docker -p TimeoutStopUSec --value)"
else
  echo "    [!] Couldn't write it. Without it, shutting this machine down gives"
  echo "        VMs only 90 s: their guests may lose power mid-shutdown."
fi

if [ "$SERVICE" = 1 ]; then
  echo "==> Checking Docker..."
  if ! docker info &>/dev/null; then
    echo "    [!] Docker isn't reachable for $USER (not installed, daemon not"
    echo "        running, or $USER isn't in the 'docker' group). Fix that first."
    exit 1
  fi

  if ! "$INSTALL_DIR/dockerhv" user list | grep -q ' admin$'; then
    echo "==> No admin yet. Create the first one (the password is asked twice):"
    read -r -p "    Admin user name: " ADMIN
    "$INSTALL_DIR/dockerhv" user add "$ADMIN" --role admin
  fi

  if [ -f "$DESKTOP_FILE" ]; then
    echo "==> Removing the desktop launcher (this machine is a server now)..."
    rm -f "$DESKTOP_FILE"
    command -v update-desktop-database &>/dev/null && update-desktop-database "$HOME/.local/share/applications" 2>/dev/null || true
    pkill -x -u "$USER" -f "$INSTALL_DIR/dockerhv --port [0-9]*" 2>/dev/null || true
  fi

  # What the admin added to the service (a certificate: --tls-cert,
  # --tls-key) stays.
  EXTRA=
  if [ -f "$UNIT" ]; then
    EXTRA="$(sed -n 's/^ExecStart=[^ ]* *//p' "$UNIT" | tail -1 | sed -E 's/(^| )--?service( |$)/ /; s/(^| )--?port[ =][0-9]+//; s/^ +//; s/ +$//')"
    [ -n "$EXTRA" ] && echo "==> Keeping the service's own options: $EXTRA"
  fi

  echo "==> Writing $UNIT (sudo)..."
  printf '%s\n' \
    "[Unit]" \
    "Description=GODockerHV (service mode: HTTPS + login)" \
    "After=docker.service network-online.target" \
    "Wants=docker.service network-online.target" \
    "" \
    "[Service]" \
    "User=$USER" \
    "Group=$(id -gn)" \
    "SupplementaryGroups=docker kvm" \
    "ExecStart=$INSTALL_DIR/dockerhv --service --port $PORT${EXTRA:+ $EXTRA}" \
    "Restart=on-failure" \
    "RestartSec=5" \
    "" \
    "[Install]" \
    "WantedBy=multi-user.target" | sudo tee "$UNIT" >/dev/null
  sudo systemctl daemon-reload
  sudo systemctl enable godockerhv >/dev/null 2>&1
  sudo systemctl restart godockerhv
  sleep 2
  if ! systemctl is-active --quiet godockerhv; then
    echo "    [!] The service didn't start; see: journalctl -u godockerhv"
    exit 1
  fi
  echo ""
  echo "Done. GODockerHV runs as a service: https://$(hostname -f 2>/dev/null || hostname):$PORT/"
  echo "The certificate is self-signed; its SHA-256 (compare with the browser's):"
  sudo journalctl -u godockerhv -n 50 --no-pager | grep -o 'SHA-256 .*' | tail -1 || true
  echo "Users: $INSTALL_DIR/dockerhv user add|passwd|del|list   Logs: journalctl -u godockerhv"
  exit 0
fi

if [ -f "$UNIT" ]; then
  echo "==> Removing the server service (this machine is a desktop now)..."
  sudo systemctl disable --now godockerhv >/dev/null 2>&1 || true
  sudo rm -f "$UNIT"
  sudo systemctl daemon-reload
fi

echo "==> Writing desktop launcher (port $PORT)..."
mkdir -p "$HOME/.local/share/applications"
cat > "$DESKTOP_FILE" <<EOF
[Desktop Entry]
Type=Application
Name=GODockerHV
Comment=QEMU/KVM VM manager running inside Docker — Go+web rewrite
Exec=$INSTALL_DIR/dockerhv --port $PORT
Icon=$INSTALL_DIR/icon.svg
Terminal=false
Categories=System;Emulator;
EOF

if command -v update-desktop-database &>/dev/null; then
  update-desktop-database "$HOME/.local/share/applications" 2>/dev/null || true
fi

echo "==> Checking dependencies..."
if ! command -v docker &>/dev/null; then
  echo "    [!] docker CLI not found."
  echo "        Install Docker Engine: https://docs.docker.com/engine/install/"
  echo "        (Debian instructions:  https://docs.docker.com/engine/install/debian/)"
elif ! docker info &>/dev/null; then
  echo "    [!] Docker is installed but not reachable (daemon not running, or"
  echo "        your user isn't in the 'docker' group). App will show an"
  echo "        in-browser error page with instructions on first launch."
else
  echo "    [ok] Docker is installed and reachable."
fi

echo ""
echo "Done. Installed to: $INSTALL_DIR (port $PORT)"
echo "Launch it from your application menu ('GODockerHV'), or directly:"
echo "  $INSTALL_DIR/dockerhv --port $PORT"
