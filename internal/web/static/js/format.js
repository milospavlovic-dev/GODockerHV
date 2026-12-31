// Normalizes CPU/RAM/disk into 0-1 usage fractions — the single source of
// truth for both host-section.js's sort keys and its row-rendering loop's
// progress bars, so the two never drift out of sync.
export function vmMetrics(vm) {
  const alloc = vm.allocation || {};
  const vcpus = alloc.cores ? alloc.cores * alloc.threads : 0;
  const rawCpu = vm.cpu_percent || 0;
  const ramAllocMB = alloc.ram_alloc_mb || 0;
  // Sorting/high-load use the boot disk only (disks[0]) — a VM's other
  // disks each get their own bar in the cell (see host-section.js's
  // diskCell) rather than being blended into one number, since a second
  // disk commonly holds something like a database whose own fill level
  // matters on its own.
  const bootDisk = (alloc.disks || [])[0];
  // The guest's own figure (balloon driver) when it reports one; otherwise
  // what QEMU holds on the host, which for Windows is always ~all of it.
  const memGuest = vm.guest_mem_total_mb > 0;
  return {
    cpu: vcpus ? rawCpu / vcpus : rawCpu,
    mem: memGuest ? vm.guest_mem_used_mb / vm.guest_mem_total_mb : ramAllocMB ? (vm.mem_used_mb || 0) / ramAllocMB : 0,
    memGuest,
    disk: bootDisk && bootDisk.alloc_mb ? bootDisk.used_mb / bootDisk.alloc_mb : 0,
  };
}

// The extra-disk-size inputs are GB-only (type="number", no unit letters
// possible) — qemu-img needs an explicit suffix or it treats a bare number
// as a byte count, so always append "G" before it reaches the backend.
export function normalizeDiskSize(raw) {
  return raw + "G";
}

// The API address of something of a VM. It always names the host: VMs on two
// hosts can have the same name. suffix starts with "/" or is empty.
export function vmURL(vm, suffix = "", params = {}) {
  const query = new URLSearchParams({ node: vm.node, ...params });
  return `/api/vms/${encodeURIComponent(vm.name)}${suffix}?${query}`;
}

// Shared by every "add item / remove item" list in the wizard and Modify
// dialog (ISOs, extra disks) — renders items into listEl with a Remove
// button that splices items in place and re-renders via onChange (pass the
// calling function itself so re-adds pick up the same rendering).
export function renderRemovableList(listEl, items, onChange, label = (item) => item) {
  listEl.innerHTML = "";
  items.forEach((item, i) => {
    const li = document.createElement("li");
    const span = document.createElement("span");
    span.textContent = label(item);
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = "Remove";
    li.append(span, " ", button);
    button.addEventListener("click", () => {
      items.splice(i, 1);
      onChange();
    });
    listEl.appendChild(li);
  });
}

// Escapes a value for use inside an innerHTML template literal — needed
// anywhere a name/filename that isn't fully attacker-validated (ISO
// filenames come straight from a directory listing; VM/network names
// predate this app's own name validation for anything created earlier)
// gets spliced into markup instead of set via textContent.
export function escapeHtml(value) {
  return String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

// Whether a container of this Docker state is off. A paused one or one that
// keeps restarting is not: it can be stopped.
export function isOff(state) {
  return ["created", "exited", "dead", "removing"].includes(state);
}

export function portCell(port) {
  return port ? String(port) : "—";
}

// Where the VM is reached from the dashboard's side, per network: its own
// address on "Local IP"; on "Local network" the guest takes a LAN address by
// DHCP that the host never sees (macvlan), so only its published ports on
// the node are known; a cloud VM's static address on a custom network is
// shown, but only VMs on that network reach it; everything else is reached
// through those ports.
export function vmAddress(vm, node) {
  if (vm.local_ip) return { text: vm.local_ip, title: "Static address in the host network (Local IP)" };
  const host = node.ssh_host ? node.ssh_host.replace(/^.*@/, "").replace(/:\d+$/, "") : "127.0.0.1";
  if (vm.cloud_address) {
    const ip = vm.cloud_address.replace(/\/\d+$/, "");
    const ssh = vm.ssh_port ? `, SSH port ${vm.ssh_port}` : "";
    const from = node.ssh_host ? "From outside" : "On the host itself";
    return { text: ip, title: `${ip} inside network ${vm.network}, only for VMs on that network. ${from}: ${host}${ssh}.` };
  }
  if (vm.network === "Local network") {
    return { text: "DHCP", title: `LAN address is assigned by your DHCP server and not known here; published ports on ${host}` };
  }
  return { text: host, title: `Published ports on ${host}` };
}

export function ipSortKey(vm) {
  const parts = (vm.local_ip || (vm.cloud_address || "").replace(/\/\d+$/, "")).split(".").map(Number);
  return parts.length === 4 ? parts.reduce((a, b) => a * 256 + b, 0) : -1;
}

export function mbToGB(mb) {
  return (mb / 1024).toFixed(1);
}

// ---------------------------------------------------------------------------
// Resource usage — a 0-100% progress bar per metric (CPU / Memory / Disk),
// shown directly in the table row. Current values only, straight from the
// latest /api/vms poll.
// ---------------------------------------------------------------------------

export function buildProgressBar(percent, { width = 80, muted = false } = {}) {
  const pct = Math.max(0, Math.min(100, percent || 0));
  const cls = muted ? "bar-fill muted" : pct > 80 ? "bar-fill high" : "bar-fill";
  return `<div class="bar" style="width:${width}px"><div class="${cls}" style="width:${pct}%"></div></div>`;
}
