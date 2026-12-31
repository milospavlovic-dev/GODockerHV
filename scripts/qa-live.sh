#!/usr/bin/env bash
# Live QA for GODockerHV: a throwaway desktop-mode instance in its own
# folder (local host only, own disks/backup/ISO folders), throwaway VMs
# QALIVE*. Usage: qa-live.sh <dockerhv binary> <work dir> [scenario...]
# Scenarios: lifecycle badinput interrupt service beacon localip (default:
# all but service, which briefly listens on all addresses with test users,
# and localip, which needs QA_LOCAL_IP (a free LAN address the host's
# proxy ARP will answer for) and QA_LOCAL_GW).
# Run it before every release: go build -o /tmp/dhv ./cmd/dockerhv &&
# scripts/qa-live.sh /tmp/dhv /tmp/qa-live lifecycle badinput interrupt service beacon
set -u
BIN=$(realpath "$1"); W=$(realpath -m "$2"); shift 2
SCEN=${*:-"lifecycle badinput interrupt beacon"}
PORT=7175
U=http://127.0.0.1:$PORT
H=(-H "X-Dockerhv-Request: 1" -H "Content-Type: application/json")
pass=0; fail=0
ok()   { pass=$((pass+1)); echo "  ok   $*"; }
bad()  { fail=$((fail+1)); echo "  FAIL $*"; }
check() { local d=$1; shift; if "$@"; then ok "$d"; else bad "$d"; fi; }
# api METHOD PATH [BODY] -> sets CODE and OUT
api() {
  local tmp; tmp=$(mktemp)
  CODE=$(curl -s -o "$tmp" -w '%{http_code}' -X "$1" "${H[@]}" ${3:+-d "$3"} "$U$2")
  OUT=$(cat "$tmp"); rm -f "$tmp"
}
expect() { local want=$1 d=$2; shift 2; api "$@"; [[ "$CODE" == $want ]] && ok "$d ($CODE)" || bad "$d: got $CODE, want $want: ${OUT:0:200}"; }
js() { python3 -I -c "import json,sys; d=json.load(sys.stdin); print($1)" 2>/dev/null || echo "(unreadable)"; }
state() { local st; st=$(docker inspect -f '{{.State.Status}}' "$1" 2>/dev/null | head -1); echo "${st:-gone}"; }
waitjob() { # waitjob VM: until the VM's backup/restore job is no longer running
  for _ in $(seq 1 120); do
    api GET "/api/vms/$1/backups"
    [[ $(echo "$OUT" | js 'd["job"]["running"]') == False ]] && return 0
    sleep 2
  done; return 1
}
mkvm() { # mkvm NAME VNC
  local n=$1 p=$2
  api POST /api/vms "{\"os_type\":\"Linux\",\"name\":\"$n\",\"iso_files\":[],\"disk_size\":\"1G\",\"extra_disk_sizes\":[],\"cores\":1,\"threads\":1,\"ram_gb\":1,\"port_vnc\":$p,\"port_vnc_raw\":$((p+100)),\"port_rdp\":$((p+200)),\"port_ssh\":$((p+300)),\"network\":\"Docker\"}"
}
start_app() {
  (cd "$W" && setsid ./dockerhv --port $PORT --no-browser --idle-timeout=${1:-24h} \
     --vms-dir "$W/vms" --config "$W/config.json" > "$W/app.log" 2>&1 &)
  for _ in $(seq 1 20); do curl -s -o /dev/null "$U/api/session" && return 0; sleep 0.5; done
  echo "app did not start"; cat "$W/app.log"; exit 1
}
stop_app() { local pid; pid=$(ss -ltnpH "sport = :$PORT" | grep -o 'pid=[0-9]*' | cut -d= -f2); [ -n "$pid" ] && kill $pid; sleep 1; }
# Every start rebinds the host's helper containers (netd, autostart,
# backup) to the starting binary; hand them back to the installed app.
restore_helpers() {
  local inst=$HOME/GODockerHV/dockerhv p=7179
  [ -x "$inst" ] || { echo "WARN: no installed app, helpers still use $W/dockerhv"; return; }
  (cd "$HOME/GODockerHV" && setsid ./dockerhv --port $p --no-browser > "$W/helpers.log" 2>&1 &)
  for _ in $(seq 1 20); do curl -s -o /dev/null "http://127.0.0.1:$p/api/session" && break; sleep 0.5; done
  kill $(ss -ltnpH "sport = :$p" | grep -o 'pid=[0-9]*' | cut -d= -f2) 2>/dev/null
  echo "helpers: netd uses $(docker inspect godockerhv-netd --format '{{range .Mounts}}{{if eq .Destination "/usr/local/bin/dockerhv"}}{{.Source}}{{end}}{{end}}' 2>/dev/null || echo '(no netd)')"
}
cleanup_vms() {
  for v in $(docker ps -a --format '{{.Names}}' | grep -E '^(godockerhv-lock-)?QALIVE'); do docker rm -f "$v" >/dev/null; done
  for v in 1 2 3 4 5; do docker ps -aq --filter "label=godockerhv.job.vm=QALIVE0$v" | xargs -r docker rm -f >/dev/null; done
  docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'rm -rf /w/disks/* /w/disks/.godockerhv-* /w/backup/* /w/vms/*' 2>/dev/null
}

docker inspect debian13-hypervisor >/dev/null 2>&1 || { echo "no debian13-hypervisor image"; exit 1; }
# The folder is emptied as root below: only one this script made.
if [ -n "$(ls -A "$W" 2>/dev/null)" ] && [ ! -e "$W/.qa-live" ]; then
  echo "$W is not empty and not a folder of this script; give it an empty one"; exit 1
fi
mkdir -p "$W"/{vms,disks,iso,backup}
cp "$BIN" "$W/dockerhv.new" && mv -f "$W/dockerhv.new" "$W/dockerhv"
printf '{"disks_root":"%s/disks","iso_repo":"%s/iso","backup_dir":"%s/backup"}\n' "$W" "$W" "$W" > "$W/config.json"
touch "$W/.qa-live"
cleanup_vms
finish() { trap - EXIT INT TERM; stop_app; cleanup_vms; restore_helpers; }
trap finish EXIT
trap 'exit 130' INT TERM
start_app

for s in $SCEN; do case $s in
lifecycle)
  echo "== lifecycle: create, start, snapshot, backup, restore, restore as, delete"
  mkvm QALIVE01 18110; check "create QALIVE01 ($CODE)" test "${CODE:0:1}" = 2
  check "container exists, stopped" test "$(state QALIVE01)" = created -o "$(state QALIVE01)" = exited
  uuid0=$(js 'd["uuid"]' < "$W/disks/QALIVE01/vm.json" 2>/dev/null || docker run --rm -v "$W:/w" debian13-hypervisor cat /w/disks/QALIVE01/vm.json | js 'd["uuid"]')
  expect 409 "same name again refused" POST /api/vms "$(printf '{"os_type":"Linux","name":"QALIVE01","iso_files":[],"disk_size":"1G","cores":1,"threads":1,"ram_gb":1,"port_vnc":18111,"port_vnc_raw":18211,"port_rdp":18311,"port_ssh":18411,"network":"Docker"}')"
  expect 204 "start" POST /api/vms/QALIVE01/start
  sleep 3; check "running" test "$(state QALIVE01)" = running
  sleep 5
  CODE=$(curl -s -o /dev/null -w '%{http_code}' "$U/vm/QALIVE01/console/vnc.html"); check "console page through the proxy ($CODE)" test "$CODE" = 200
  ws() { curl -s -o /dev/null -w '%{http_code}' --max-time 3 -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' -H "Origin: $1" "$U/vm/QALIVE01/console/websockify"; }
  CODE=$(ws http://evil.example); check "console websocket from another site refused ($CODE)" test "$CODE" = 403
  CODE=$(ws "$U"); check "console websocket from the dashboard accepted ($CODE)" test "$CODE" = 101
  expect 200 "VNC password readable" GET /api/vms/QALIVE01/vnc-password
  check "VNC password is 8 chars" test "$(echo "$OUT" | js 'len(d["password"])')" = 8
  expect '4??' "snapshot of a running VM refused" POST /api/vms/QALIVE01/snapshots '{"name":"s1"}'
  expect 204 "stop (force)" POST '/api/vms/QALIVE01/stop?force=true'
  sleep 2; check "stopped" test "$(state QALIVE01)" = exited
  expect '2??' "snapshot s1" POST /api/vms/QALIVE01/snapshots '{"name":"s1"}'
  api GET /api/vms/QALIVE01/snapshots; check "snapshot listed" grep -q s1 <<<"$OUT"
  expect 202 "backup" POST /api/vms/QALIVE01/backups '{}'
  waitjob QALIVE01; api GET /api/vms/QALIVE01/backups
  check "backup job ok" test "$(echo "$OUT" | js 'd["job"].get("error","")')" = ""
  B=$(echo "$OUT" | js 'd["backups"][0]["name"]'); check "one backup listed ($B)" test "${B#QALIVE01_}" != "$B"
  docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'echo x > /w/disks/QALIVE01/qa-marker'
  expect 202 "restore in place" POST "/api/vms/QALIVE01/backups/$B/restore" '{}'
  waitjob QALIVE01; api GET /api/vms/QALIVE01/backups
  check "restore job ok" test "$(echo "$OUT" | js 'd["job"].get("error","")')" = ""
  check "file added after backup is gone" test ! -e "$W/disks/QALIVE01/qa-marker" -a "$(docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'ls /w/disks/QALIVE01/qa-marker 2>/dev/null')" = ""
  uuid1=$(docker run --rm -v "$W:/w" debian13-hypervisor cat /w/disks/QALIVE01/vm.json | js 'd["uuid"]')
  check "identity (UUID) unchanged after restore" test "$uuid0" = "$uuid1" -a "${uuid1//[^-]/}" = ----
  api GET /api/vms/QALIVE01/snapshots; check "snapshot survived restore" grep -q s1 <<<"$OUT"
  expect 202 "restore as QALIVE02" POST /api/restore "{\"node\":\"\",\"dir\":\"\",\"path\":\"$(hostname)/QALIVE01\",\"backup\":\"$B\",\"as\":\"QALIVE02\"}"
  for _ in $(seq 1 60); do api GET '/api/restore/job?name=QALIVE02'; [[ $(echo "$OUT" | js 'd.get("running")') == True ]] || break; sleep 2; done
  check "restore-as job ok ($(echo "$OUT" | js 'd.get("error","")'))" test "$(echo "$OUT" | js 'd.get("error","")')" = ""
  check "QALIVE02 container exists" test "$(state QALIVE02)" != gone
  uuid2=$(docker run --rm -v "$W:/w" debian13-hypervisor cat /w/disks/QALIVE02/vm.json 2>/dev/null | js 'd["uuid"]')
  check "copy keeps the identity (UUID)" test "$uuid2" = "$uuid1"
  api GET '/api/vms/check-name?name=QALIVE02'; check "check-name: QALIVE02 taken" test "$(echo "$OUT" | js 'd["available"]')" = False
  expect 204 "delete QALIVE02 with files" DELETE '/api/vms/QALIVE02?deleteFiles=true'
  check "QALIVE02 container gone" test "$(state QALIVE02)" = gone
  check "QALIVE02 disk folder gone" test ! -e "$W/disks/QALIVE02"
  expect '2??' "restore snapshot s1" POST /api/vms/QALIVE01/snapshots/s1/restore
  expect '2??' "delete snapshot s1" DELETE /api/vms/QALIVE01/snapshots/s1
  expect 204 "delete QALIVE01, keep files" DELETE /api/vms/QALIVE01
  api GET /api/vms/orphaned; check "kept folder shows under Recover" grep -q QALIVE01 <<<"$OUT"
  api GET '/api/vms/check-name?name=QALIVE01'; check "kept folder blocks the name" test "$(echo "$OUT" | js 'd["available"]')" = False
  expect '2??' "recover QALIVE01" POST /api/vms/QALIVE01/recreate '{}'
  check "recovered container exists" test "$(state QALIVE01)" != gone
  expect 204 "delete its backup" DELETE "/api/vms/QALIVE01/backups/$B"
  api GET /api/vms/QALIVE01/backups; check "no backups left" test "$(echo "$OUT" | js 'len(d["backups"])')" = 0
  expect 204 "delete QALIVE01 with files" DELETE '/api/vms/QALIVE01?deleteFiles=true'
  check "QALIVE01 container gone" test "$(state QALIVE01)" = gone
  ;;
badinput)
  echo "== bad input: every field refused with 400, nothing created"
  base='"os_type":"Linux","iso_files":[],"extra_disk_sizes":[],"cores":1,"threads":1,"ram_gb":1,"network":"Docker","port_vnc_raw":18520,"port_rdp":18521,"port_ssh":18522'
  for b in \
    "\"name\":\"../x\",\"disk_size\":\"1G\",\"port_vnc\":18510" \
    "\"name\":\"a;b\",\"disk_size\":\"1G\",\"port_vnc\":18510" \
    "\"name\":\"-x\",\"disk_size\":\"1G\",\"port_vnc\":18510" \
    "\"name\":\"QALIVE09\",\"disk_size\":\"1G; rm\",\"port_vnc\":18510" \
    "\"name\":\"QALIVE09\",\"disk_size\":\"1G\",\"port_vnc\":18510,\"iso_files\":[\"a\$(id).iso\"]" \
    "\"name\":\"QALIVE09\",\"disk_size\":\"1G\",\"port_vnc\":18510,\"iso_files\":[\"../etc/passwd\"]" \
    "\"name\":\"QALIVE09\",\"disk_size\":\"1G\",\"port_vnc\":18510,\"network_mac\":\"zz\"" \
    "\"name\":\"QALIVE09\",\"disk_size\":\"1G\",\"port_vnc\":18510,\"cores\":0" \
    ; do expect '4??' "create with ${b:0:60}" POST /api/vms "{$base,$b}"; done
  check "nothing named QALIVE09 created" test "$(state QALIVE09)" = gone
  expect 400 "multicast network with IPv6 group" POST /api/networks '{"name":"qa6","mcast_addr":"ff02::1","mcast_port":4321}'
  expect 400 "multicast network with port 70000" POST /api/networks '{"name":"qa7","mcast_addr":"239.1.2.3","mcast_port":70000}'
  expect '4??' "backup name with ../" DELETE '/api/vms/QALIVE01/backups/..%2F..%2Fx_2026-12-05_120000'
  expect 400 "restore as ../x" POST /api/restore '{"path":"h/QALIVE01","backup":"QALIVE01_2026-12-05_120000","as":"../x"}'
  expect 400 "restore from path with .." POST /api/restore '{"path":"../../etc","backup":"QALIVE01_2026-12-05_120000","as":"QALIVE09"}'
  expect '4??' "invalid JSON" POST /api/vms '{"name":'
  curl -s -o /dev/null -w '%{http_code}' -X POST "$U/api/vms/QALIVE01/start" > "$W/code"; check "POST without the CSRF header ($(cat "$W/code"))" test "$(cat "$W/code")" = 403
  CODE=$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: evil.example:7175' "$U/api/vms"); check "foreign Host header refused ($CODE)" test "$CODE" = 403
  ;;
interrupt)
  echo "== interrupted jobs: nothing left behind may keep a VM from starting"
  mkvm QALIVE03 18610; check "create QALIVE03 ($CODE)" test "${CODE:0:1}" = 2
  docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'head -c 700M /dev/urandom > /w/disks/QALIVE03/pad.bin'
  expect 202 "backup" POST /api/vms/QALIVE03/backups '{}'
  sleep 2; stop_app
  check "app killed mid-backup (lock left: $(docker ps -a --format '{{.Names}}' | grep -c '^godockerhv-lock-QALIVE03'))" true
  for _ in $(seq 1 60); do docker ps --filter label=godockerhv.job.vm=QALIVE03 -q | grep -q . || break; sleep 1; done
  start_app
  api GET /api/vms/QALIVE03/backups
  check "half backup listed as never finished" test "$(echo "$OUT" | js 'all(b.get("incomplete") for b in d["backups"])')" = True
  expect 204 "VM starts right after the killed backup" POST /api/vms/QALIVE03/start
  expect 204 "stop" POST '/api/vms/QALIVE03/stop?force=true'
  expect 202 "a new backup works" POST /api/vms/QALIVE03/backups '{}'
  waitjob QALIVE03; api GET /api/vms/QALIVE03/backups
  B=$(echo "$OUT" | js '[b["name"] for b in d["backups"] if not b.get("incomplete")][0]'); check "complete backup $B" test "${B#QALIVE03_}" != "$B"
  for b in $(echo "$OUT" | js '" ".join(b["name"] for b in d["backups"] if b.get("incomplete"))'); do
    expect 204 "delete the never-finished one from the Restore list" DELETE "/api/restore?node=&dir=&path=$(hostname)/QALIVE03&backup=$b"
  done
  docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'echo x > /w/disks/QALIVE03/qa-marker'
  expect 202 "restore" POST "/api/vms/QALIVE03/backups/$B/restore" '{}'
  sleep 2; stop_app
  for _ in $(seq 1 60); do docker ps --filter label=godockerhv.job.vm=QALIVE03 -q | grep -q . || break; sleep 1; done
  check "app killed mid-restore: VM folder still there" docker run --rm -v "$W:/w" debian13-hypervisor test -f /w/disks/QALIVE03/vm.json -a -f /w/disks/QALIVE03/QALIVE03.qcow2
  start_app
  expect 204 "VM starts right after the killed restore" POST /api/vms/QALIVE03/start
  expect 204 "stop" POST '/api/vms/QALIVE03/stop?force=true'
  # a restore stopped between the two renames of the NFS fallback
  docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'mv /w/disks/QALIVE03 /w/disks/.godockerhv-old-QALIVE03'
  expect 202 "restore again after a stop between the renames" POST "/api/vms/QALIVE03/backups/$B/restore" '{}'
  waitjob QALIVE03; api GET /api/vms/QALIVE03/backups
  check "restore ok ($(echo "$OUT" | js 'd["job"].get("error","")'))" test "$(echo "$OUT" | js 'd["job"].get("error","")')" = ""
  check "restored folder in place, marker gone" docker run --rm -v "$W:/w" debian13-hypervisor sh -c 'test -f /w/disks/QALIVE03/vm.json && ! test -e /w/disks/QALIVE03/qa-marker && ! test -e /w/disks/.godockerhv-old-QALIVE03'
  expect 204 "delete QALIVE03 with files" DELETE '/api/vms/QALIVE03?deleteFiles=true'
  expect 204 "delete the backup of the deleted VM from the Restore list" DELETE "/api/restore?node=&dir=&path=$(hostname)/QALIVE03&backup=$B"
  api GET /api/restore; check "no QALIVE03 backups left" test "$(echo "$OUT" | js 'sum(1 for b in d["backups"] if b["vm"]=="QALIVE03")')" = 0
  expect 404 "deleting it again: not found" DELETE "/api/restore?node=&dir=&path=$(hostname)/QALIVE03&backup=$B"
  expect 400 "delete with ../ in the path" DELETE "/api/restore?node=&dir=&path=..%2F..&backup=$B"
  ;;
service)
  echo "== service mode: two users at once, roles, password change, logout, throttle"
  stop_app
  SP=7176; SU=https://127.0.0.1:$SP
  apw=$(head -c 18 /dev/urandom | base64 | tr -d '/+='); opw=$(head -c 18 /dev/urandom | base64 | tr -d '/+=')
  rm -f "$W/users.json"
  printf '%s\n%s\n' "$apw" "$apw" | "$W/dockerhv" user add qa-admin --role admin --config "$W/config.json" >/dev/null 2>&1
  printf '%s\n%s\n' "$opw" "$opw" | "$W/dockerhv" user add qa-op --role operator --config "$W/config.json" >/dev/null 2>&1
  (cd "$W" && setsid ./dockerhv --service --port $SP --vms-dir "$W/vms" --config "$W/config.json" > "$W/svc.log" 2>&1 &)
  for _ in $(seq 1 20); do curl -sk -o /dev/null "$SU/login" && break; sleep 0.5; done
  # sapi JAR METHOD PATH [BODY] -> CODE, OUT
  sapi() { local tmp; tmp=$(mktemp); CODE=$(curl -sk -o "$tmp" -w '%{http_code}' -b "$1" -c "$1" -X "$2" -H "X-Dockerhv-Request: 1" -H "Content-Type: application/json" ${4:+-d "$4"} "$SU$3"); OUT=$(cat "$tmp"); rm -f "$tmp"; }
  sexp() { local want=$1 d=$2; shift 2; sapi "$@"; [[ "$CODE" == $want ]] && ok "$d ($CODE)" || bad "$d: got $CODE, want $want: ${OUT:0:160}"; }
  A=$W/a.jar; O=$W/o.jar; X=$W/x.jar; rm -f "$A" "$O" "$X"
  sexp 401 "no session: API refused" "$X" GET /api/vms
  CODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "http://127.0.0.1:$SP/api/vms"); check "plain HTTP not served (got ${CODE})" test "$CODE" != 200
  sexp 204 "admin logs in" "$A" POST /api/login "{\"user\":\"qa-admin\",\"password\":\"$apw\"}"
  sexp 204 "operator logs in (both sessions open)" "$O" POST /api/login "{\"user\":\"qa-op\",\"password\":\"$opw\"}"
  sexp 200 "admin sees VMs" "$A" GET /api/vms
  sexp 200 "operator sees VMs" "$O" GET /api/vms
  sapi "$A" POST /api/vms "{\"os_type\":\"Linux\",\"name\":\"QALIVE04\",\"iso_files\":[],\"disk_size\":\"1G\",\"cores\":1,\"threads\":1,\"ram_gb\":1,\"port_vnc\":18710,\"port_vnc_raw\":18711,\"port_rdp\":18712,\"port_ssh\":18713,\"network\":\"Docker\"}"
  check "admin creates QALIVE04 ($CODE)" test "${CODE:0:1}" = 2
  sexp 403 "operator can't create a VM" "$O" POST /api/vms '{"name":"QALIVE05"}'
  sexp 403 "operator can't delete a VM" "$O" DELETE /api/vms/QALIVE04
  sexp 403 "operator can't read settings" "$O" GET /api/config
  sexp 403 "operator can't browse host folders" "$O" GET '/api/browse?path=/'
  sexp 403 "operator can't make a backup" "$O" POST /api/vms/QALIVE04/backups '{}'
  sexp 403 "operator can't read the audit log" "$O" GET /api/audit
  sexp 204 "operator starts QALIVE04" "$O" POST /api/vms/QALIVE04/start
  sexp 200 "operator reads the VNC password" "$O" GET /api/vms/QALIVE04/vnc-password
  sexp 204 "admin stops it" "$A" POST '/api/vms/QALIVE04/stop?force=true'
  sapi "$A" GET /api/audit; check "audit has the operator's start" grep -q 'qa-op' <<<"$OUT"
  npw=$(head -c 18 /dev/urandom | base64 | tr -d '/+=')
  printf '%s\n%s\n' "$npw" "$npw" | "$W/dockerhv" user passwd qa-op --config "$W/config.json" >/dev/null 2>&1
  sexp 401 "operator's session ends when the password changes" "$O" GET /api/vms
  sexp 200 "admin's session stays" "$A" GET /api/vms
  sexp 401 "old operator password refused" "$O" POST /api/login "{\"user\":\"qa-op\",\"password\":\"$opw\"}"
  sexp 204 "new operator password works" "$O" POST /api/login "{\"user\":\"qa-op\",\"password\":\"$npw\"}"
  cp "$O" "$W/o-copy.jar"
  sexp 204 "operator logs out" "$O" POST /api/logout
  sexp 401 "the logged-out cookie is dead" "$W/o-copy.jar" GET /api/vms
  for i in 1 2 3 4 5 6; do sapi "$X" POST /api/login '{"user":"qa-admin","password":"wrong-password"}'; done
  check "6 wrong passwords: throttled ($CODE)" test "$CODE" = 429
  sexp 429 "even the right password waits while throttled" "$X" POST /api/login "{\"user\":\"qa-admin\",\"password\":\"$apw\"}"
  sexp 200 "an open admin session is not affected" "$A" GET /api/vms
  sexp 204 "admin deletes QALIVE04" "$A" DELETE '/api/vms/QALIVE04?deleteFiles=true'
  kill $(ss -ltnpH "sport = :$SP" | grep -o 'pid=[0-9]*' | cut -d= -f2) 2>/dev/null; sleep 1
  rm -f "$W/users.json" "$A" "$O" "$X" "$W/o-copy.jar"
  start_app
  ;;
localip)
  echo "== Local IP: a guest's packets leave only with its own address"
  [ -n "${QA_LOCAL_IP:-}" ] && [ -n "${QA_LOCAL_GW:-}" ] || { bad "set QA_LOCAL_IP and QA_LOCAL_GW"; continue; }
  cat > "$W/sniff.py" <<'PY'
import socket, struct, sys, time, select
socks = []
for ifn in sys.argv[2:]:
    s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.ntohs(3)); s.bind((ifn, 0)); socks.append((ifn, s))
end = time.time() + float(sys.argv[1])
while time.time() < end:
    r, _, _ = select.select([s for _, s in socks], [], [], 0.5)
    for ifn, s in socks:
        if s not in r: continue
        p = s.recv(2048)
        if p[12:14] != b"\x08\x00": continue
        ip = p[14:]; ihl = (ip[0] & 15) * 4
        if len(ip) < 28 or ip[9] != 17 or struct.unpack('!H', ip[ihl+2:ihl+4])[0] != 39999: continue
        print(f"{ifn} {ip[ihl+8:].decode(errors='replace')}", flush=True)
PY
  cat > "$W/inject.py" <<'PY'
import socket, struct, sys
iface, smac, dmac = sys.argv[1:4]
def csum(b):
    s = sum(struct.unpack('!%dH' % (len(b)//2), b)); s = (s >> 16) + (s & 0xffff); s += s >> 16
    return ~s & 0xffff
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW); s.bind((iface, 0))
for spec in sys.argv[4:]:
    src, dst, tag = spec.split(',')
    udp = struct.pack('!HHHH', 40000, 39999, 8 + len(tag), 0) + tag.encode()
    hdr = struct.pack('!BBHHHBBH4s4s', 0x45, 0, 20 + len(udp), 1, 0, 64, 17, 0, socket.inet_aton(src), socket.inet_aton(dst))
    hdr = hdr[:10] + struct.pack('!H', csum(hdr)) + hdr[12:]
    for _ in range(3):
        s.send(bytes.fromhex(dmac.replace(':', '')) + bytes.fromhex(smac.replace(':', '')) + b'\x08\x00' + hdr + udp)
PY
  mkvm QALIVE05 18810; check "create QALIVE05 ($CODE)" test "${CODE:0:1}" = 2
  expect 200 "put it on Local IP $QA_LOCAL_IP" POST /api/vms/QALIVE05/network "{\"network\":\"Local IP\",\"local_ips\":[{\"ip\":\"$QA_LOCAL_IP\",\"gateway\":\"$QA_LOCAL_GW\"}]}"
  up=$(echo "$OUT" | js 'd["uplink"]'); mac=$(echo "$OUT" | js 'd["mac"]')
  expect 204 "start" POST /api/vms/QALIVE05/start
  for _ in $(seq 1 30); do
    ip -4 route show table all | grep -q "^$QA_LOCAL_IP .*proto 211" && \
      docker run --rm --network host --cap-add NET_ADMIN debian13-hypervisor iptables -S GODOCKERHV-LIP 2>/dev/null | grep -q "$QA_LOCAL_IP" && break
    sleep 1
  done
  check "netd set up the route and the bridge chain" bash -c "ip -4 route show table all | grep -q '^$QA_LOCAL_IP .*proto 211'"
  (docker run --rm --network host --cap-add NET_RAW -v "$W:/s:ro" debian13-hypervisor python3 -I /s/sniff.py 10 "$up" > "$W/cap.txt" 2>&1 &)
  sleep 3
  docker run --rm --network container:QALIVE05 --cap-add NET_RAW -v "$W:/s:ro" debian13-hypervisor python3 -I /s/inject.py eth0 "$mac" "$(cat /sys/class/net/dhv-routed/address)" \
    "$QA_LOCAL_IP,$QA_LOCAL_GW,own" "10.9.9.9,$QA_LOCAL_GW,spoof-foreign" "172.19.0.99,$QA_LOCAL_GW,spoof-docker"
  sleep 9
  check "own address leaves through $up" grep -q "$up own" "$W/cap.txt"
  check "made-up sources don't leave ($(grep -c spoof "$W/cap.txt") seen)" bash -c "! grep -q spoof '$W/cap.txt'"
  expect 204 "stop" POST '/api/vms/QALIVE05/stop?force=true'
  sleep 5
  check "netd removed the VM's route" bash -c "! ip -4 route show table all | grep -q '^$QA_LOCAL_IP .*proto 211'"
  expect 204 "delete QALIVE05 with files" DELETE '/api/vms/QALIVE05?deleteFiles=true'
  ;;
beacon)
  echo "== desktop tab close: beacon stops the app, a reload keeps it"
  stop_app; start_app 24h
  api POST /api/shutdown; curl -s -o /dev/null "$U/"; sleep 4
  check "reload right after the beacon keeps the app" curl -s -o /dev/null "$U/api/session"
  api POST /api/shutdown; sleep 6
  check "beacon without reload stops the app" bash -c "! curl -s -o /dev/null --max-time 2 $U/api/session"
  start_app
  ;;
esac; done

finish
echo "== $pass ok, $fail failed"
[ $fail -eq 0 ]
