#!/bin/bash
exec 2>&1
{{template "early-stop"}}
echo "[INFO] The VM clock starts at $(date '+%F %T %Z'), the local time of the host."

echo "[INFO] Creating working directories..."
mkdir -p /win_data/swtpm-state

echo "[INFO] Ensuring UEFI Secure Boot NVRAM files..."
cp -n /usr/share/OVMF/OVMF_VARS_4M.ms.fd /win_data/OVMF_VARS_4M.ms.fd 2>/dev/null

echo "[INFO] Ensuring the virtual hard disk..."
if [ ! -f /win_data/{{.VMName}}.qcow2 ]; then
  echo "[INFO] Hard disk not found. Creating an empty {{.DiskSize}} disk..."
  qemu-img create -f qcow2 /win_data/{{.VMName}}.qcow2 {{.DiskSize}}
fi
{{range .ExtraDisks}}if [ ! -f /win_data/{{$.VMName}}-data{{.Index}}.qcow2 ]; then
  echo "[INFO] Creating extra disk {{.Index}} ({{.Size}})..."
  qemu-img create -f qcow2 /win_data/{{$.VMName}}-data{{.Index}}.qcow2 {{.Size}}
fi
{{end}}
echo "[INFO] Starting the virtual TPM chip (swtpm)..."
swtpm socket --tpmstate dir=/win_data/swtpm-state --ctrl type=unixio,path=/win_data/swtpm-cuse.sock --tpm2 &
sleep 2

echo "[INFO] Starting the noVNC web interface on port 8006..."
/usr/share/novnc/utils/novnc_proxy --web /usr/share/novnc --vnc 0.0.0.0:5900 --listen 8006 --heartbeat 30 &
sleep 2

echo "--------------------------------------------------------"
echo "[OK] Container is configured!"
echo "[INFO] Open your browser at: http://localhost:8006"
echo "[INFO] Starting the Windows 11 KVM virtual machine..."
echo "--------------------------------------------------------"

( while [ ! -S /data/qmp.sock ]; do sleep 0.1; done; chmod 666 /data/qmp.sock ) &
( while [ ! -S /data/qmp-stats.sock ]; do sleep 0.1; done; chmod 666 /data/qmp-stats.sock ) &

# Stack networks (see vm.StackNetConf): extra SLIRP options, written by the
# app. Checked here too, since anything else in this option (guestfwd=...cmd:)
# would run commands in the container.
NET0_EXTRA=""
if [ -s /data/stack-net.conf ]; then
  NET0_EXTRA=$(head -c 4096 /data/stack-net.conf | tr -d '\n')
  if [ -n "$NET0_EXTRA" ] && ! printf '%s' "$NET0_EXTRA" | grep -qxE '(,(hostfwd=tcp:0\.0\.0\.0:[0-9]{1,5}-:[0-9]{1,5}|dnssearch=[A-Za-z0-9][A-Za-z0-9_.-]{0,63}))*'; then
    echo "[WARN] Ignoring /data/stack-net.conf: unexpected content"
    NET0_EXTRA=""
  fi
fi

{{if .LANEnabled}}echo "[INFO] Setting up LAN bridge (macvlan passthrough)..."
LAN_IFACE=""
LAN_WAIT=0
while [ -z "$LAN_IFACE" ] && [ "$LAN_WAIT" -lt 100 ]; do
  for n in $(ls /sys/class/net/); do
    if ip -d link show "$n" 2>/dev/null | grep -q "macvlan"; then
      LAN_IFACE="$n"
      break
    fi
  done
  if [ -z "$LAN_IFACE" ]; then
    sleep 0.1
    LAN_WAIT=$((LAN_WAIT + 1))
  fi
done
if [ -z "$LAN_IFACE" ]; then
  echo "[WARN] No macvlan LAN interface found after 10s - booting without LAN bridge"
  LAN_MAC="52:54:00:00:00:00"
else
  LAN_MAC=$(cat /sys/class/net/"$LAN_IFACE"/address)
  ip link set "$LAN_IFACE" up
  sysctl -qw net.ipv6.conf."$LAN_IFACE".disable_ipv6=1 2>/dev/null || true
  ip link add name br-lan type bridge stp_state 0 forward_delay 0
  ip link set br-lan up
  ip link set "$LAN_IFACE" master br-lan
  ip tuntap add dev tap-lan mode tap
  ip link set tap-lan up
  ip link set tap-lan master br-lan
  # eth1 and the guest deliberately share one MAC (see the earlier
  # MAC-mismatch fix) — but the kernel automatically registers an
  # interface's own MAC as a permanent bridge FDB entry pointing at its
  # own port. That entry claims the shared MAC belongs to eth1 itself, so
  # inbound frames for it never reach tap-lan at all (confirmed live: they
  # never even leave eth1). Remove that self-entry, then pin the MAC to
  # tap-lan explicitly — that's where it actually needs to go.
  bridge fdb del "$LAN_MAC" dev "$LAN_IFACE" master 2>/dev/null || true
  bridge fdb add "$LAN_MAC" dev tap-lan master static
fi

{{end}}{{if .LocalIPMAC}}echo "[INFO] Setting up Local IP bridge (routed)..."
LIP_MAC="{{.LocalIPMAC}}"
LIP_MAC="${LIP_MAC,,}"
LIP_IFACE=""
LIP_WAIT=0
while [ -z "$LIP_IFACE" ] && [ "$LIP_WAIT" -lt 100 ]; do
  for n in $(ls /sys/class/net/); do
    if [ "$(cat /sys/class/net/"$n"/address 2>/dev/null)" = "$LIP_MAC" ]; then
      LIP_IFACE="$n"
      break
    fi
  done
  if [ -z "$LIP_IFACE" ]; then
    sleep 0.1
    LIP_WAIT=$((LIP_WAIT + 1))
  fi
done
if [ -z "$LIP_IFACE" ]; then
  echo "[WARN] No interface with MAC $LIP_MAC found after 10s - booting without Local IP bridge"
else
  # Docker's transit address on this veth is never used: the guest owns the
  # MAC and its static LAN address, the host routes that address here.
  ip addr flush dev "$LIP_IFACE"
  ip link set "$LIP_IFACE" up
  sysctl -qw net.ipv6.conf."$LIP_IFACE".disable_ipv6=1 2>/dev/null || true
  ip link add name br-lip type bridge stp_state 0 forward_delay 0
  ip link set br-lip up
  ip link set "$LIP_IFACE" master br-lip
  ip tuntap add dev tap-lip mode tap
  ip link set tap-lip up
  ip link set tap-lip master br-lip
  # Same shared-MAC FDB fix as the LAN bridge above.
  bridge fdb del "$LIP_MAC" dev "$LIP_IFACE" master 2>/dev/null || true
  bridge fdb add "$LIP_MAC" dev tap-lip master static
fi
# SLIRP (net0) would carry the guest's outbound traffic out through this
# container's NAT, i.e. through the host. A Local IP guest leaves through its
# own gateway only, so the container opens no outbound connections; inbound
# published ports (RDP/SSH/noVNC) and their replies still pass. QEMU's
# restrict=on would do the same but also stops SLIRP's DHCP, so a guest
# still on DHCP loses its address and the published ports with it.
iptables -A OUTPUT -o lo -j ACCEPT
iptables -A OUTPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
iptables -A OUTPUT -j DROP || echo "[WARN] iptables missing (old image) - SLIRP can still reach out through the host"
# SLIRP hands the guest the real client address of a published-port
# connection (Docker's bridge gateway), and the guest answers that through
# its LAN gateway, not back through SLIRP. As loopback, SLIRP shows it as
# 10.0.2.2, which the guest reaches over net0.
iptables -t nat -A INPUT -p tcp -m multiport --dports 22,3389 -j SNAT --to-source 127.0.0.1

{{end}}qemu-system-x86_64 \
  -enable-kvm \
  -machine q35 \
  -global ICH9-LPC.disable_s3=1 \
  -global ICH9-LPC.disable_s4=1 \
  -cpu host,hv_relaxed,hv_spinlocks=0x1fff,hv_vapic,hv_time,hv_frequencies,hv_stimer,hv_synic,hv_runtime,hv_stimer_direct,hv_ipi,hv_reset,hv_vpindex,hv_tlbflush,hv_tlbflush_ext,hv_avic,hv_xmm_input,hv_evmcs,hv_vendor_id=kvmhyperv \
  -uuid {{.UUID}} \
  -smp {{.CPUCount}},sockets=1,cores={{.Cores}},threads={{.Threads}} \
  -m {{.RAMMB}} \
  -device virtio-vga,max_hostmem=512M \
  -display none \
  -boot order=c,menu=on,strict=on \
  -device qemu-xhci \
  -device usb-tablet \
  -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.ms.fd \
  -drive if=pflash,format=raw,file=/win_data/OVMF_VARS_4M.ms.fd \
  -object iothread,id=io0 \
  -device virtio-blk-pci,drive=disk,iothread=io0 \
  -drive file=/win_data/{{.VMName}}.qcow2,id=disk,format=qcow2,cache=none,aio=threads,discard=unmap,detect-zeroes=unmap,if=none \
{{range .ExtraDisks}}  -device virtio-blk-pci,drive=disk{{.Index}} \
  -drive file=/win_data/{{$.VMName}}-data{{.Index}}.qcow2,id=disk{{.Index}},format=qcow2,cache=none,if=none \
{{end}}{{range .ISOFiles}}  -drive "file=/iso_repo/{{.File}},media=cdrom,id=iso{{.Index}},snapshot=on" \
{{end}}  -chardev socket,id=chrtpm,path=/win_data/swtpm-cuse.sock \
  -tpmdev emulator,id=tpm0,chardev=chrtpm \
  -device tpm-tis,tpmdev=tpm0 \
  -object rng-random,filename=/dev/urandom,id=rng0 \
  -device virtio-rng-pci,rng=rng0 \
  -device virtio-net-pci,netdev=net0 \
  -netdev "user,id=net0,hostfwd=tcp:0.0.0.0:3389-:3389,hostfwd=tcp:0.0.0.0:22-:22$NET0_EXTRA" \
{{if .PeerMcastAddr}}  -device virtio-net-pci,netdev=net1,mac={{.PeerMAC}} \
  -netdev socket,id=net1,mcast={{.PeerMcastAddr}}:{{.PeerMcastPort}} \
{{end}}{{if .LANEnabled}}  -netdev tap,id=netlan,ifname=tap-lan,script=no,downscript=no \
  -device virtio-net-pci,netdev=netlan,mac=$LAN_MAC \
{{end}}{{if .LocalIPMAC}}  -netdev tap,id=netlip,ifname=tap-lip,script=no,downscript=no \
  -device virtio-net-pci,netdev=netlip,mac={{.LocalIPMAC}} \
{{end}}  -rtc base=localtime,clock=host \
  -qmp unix:/data/qmp.sock,server=on,wait=off \
  -qmp unix:/run/qmp-ctl.sock,server=on,wait=off \
  -qmp unix:/data/qmp-stats.sock,server=on,wait=off \
  -device virtio-balloon-pci,id=balloon0,guest-stats-polling-interval=5,free-page-reporting=on \
  -object secret,id=vncpwd,format=raw,file=/win_data/vnc.pwd \
  -vnc 0.0.0.0:0,lossy=off,password-secret=vncpwd \
  -device virtio-serial-pci \
  -device virtserialport,chardev=qga0,name=org.qemu.guest_agent.0 \
  -chardev socket,id=qga0,path=/var/run/swtpm/qemu-ga.sock,server=on,wait=off &
{{template "acpi-stop"}}
