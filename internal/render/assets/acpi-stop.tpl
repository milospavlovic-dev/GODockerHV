{{define "early-stop"}}
# As PID 1, bash without a trap never gets these signals: a stop asked for in
# the first seconds would be lost and end in a SIGKILL of the running guest.
# "acpi-stop" replaces this once QEMU runs.
trap 'echo "[INFO] Stopped before the VM was up"; exit 0' TERM INT USR1
{{end}}{{define "acpi-stop"}}QEMU_PID=$!

# Docker stops a container with SIGTERM. Sent to QEMU itself it would quit at
# once and the guest would lose power mid-write, so this script stays PID 1:
# SIGTERM asks the guest to shut down and waits for it. First through the
# QEMU guest agent (virtio-win guest tools / qemu-guest-agent), which works
# whatever the guest's power-button setting is, then the ACPI power button
# as well, for guests without the agent. After GUEST_SHUTDOWN_WAIT seconds
# QEMU is told to quit anyway; that must stay below the container's stop
# timeout (docker.StopTimeoutSeconds), which in turn stays below
# docker.service's stop timeout (install.sh's drop-in), or a host shutdown
# SIGKILLs QEMU instead. A Windows guest busy with updates was seen needing
# over 66 s. SIGUSR1 is the app's "Force stop": quit QEMU right away.
GUEST_SHUTDOWN_WAIT=170

guest_shutdown() {
  echo "[INFO] Stop requested: asking the guest to shut down (up to ${GUEST_SHUTDOWN_WAIT}s)..."
  python3 - <<'PY'
import json, socket
s = socket.socket(socket.AF_UNIX)
s.settimeout(2)
try:
    s.connect("/var/run/swtpm/qemu-ga.sock")
    f = s.makefile("rw")
    f.write(json.dumps({"execute": "guest-ping"}) + "\n")
    f.flush()
    json.loads(f.readline())
    f.write(json.dumps({"execute": "guest-shutdown", "arguments": {"mode": "powerdown"}}) + "\n")
    f.flush()
    print("[INFO] Guest agent accepted the shutdown request")
except (OSError, ValueError):
    print("[INFO] No guest agent answered - relying on the ACPI power button")
PY
  python3 - <<'PY' || { echo "[WARN] Could not reach QEMU's control socket - quitting QEMU"; kill -TERM "$QEMU_PID"; }
import json, socket
s = socket.socket(socket.AF_UNIX)
s.settimeout(5)
s.connect("/run/qmp-ctl.sock")
f = s.makefile("rw")
f.readline()
for cmd in ("qmp_capabilities", "system_powerdown"):
    f.write(json.dumps({"execute": cmd}) + "\n")
    f.flush()
    while True:
        r = json.loads(f.readline())
        if "error" in r:
            raise SystemExit(r["error"].get("desc", "QMP error"))
        if "return" in r:
            break
PY
  ( sleep "$GUEST_SHUTDOWN_WAIT"; kill -0 "$QEMU_PID" 2>/dev/null && echo "[WARN] Guest still running after ${GUEST_SHUTDOWN_WAIT}s - quitting QEMU" && kill -TERM "$QEMU_PID" ) &
}

force_stop() {
  echo "[INFO] Force stop: quitting QEMU now"
  kill -TERM "$QEMU_PID"
}

trap guest_shutdown TERM INT
trap force_stop USR1

while :; do
  wait "$QEMU_PID"
  rc=$?
  kill -0 "$QEMU_PID" 2>/dev/null || exit "$rc"
done
{{end}}