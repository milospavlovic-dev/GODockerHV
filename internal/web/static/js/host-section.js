import { showAlert, askConfirm } from "./dialogs/notice.js";
import { callAPI, callAPIJSON, POLL } from "./api.js";
import { escapeHtml, vmURL, portCell, mbToGB, buildProgressBar, vmMetrics, vmAddress, ipSortKey, isOff } from "./format.js";
import { showVNCPassword } from "./dialogs/vnc-password.js";
import { openVMLog } from "./dialogs/vm-log.js";
import { openDeleteDialog } from "./dialogs/delete.js";
import { openSnapshotsDialog } from "./dialogs/snapshots.js";
import { openBackupsDialog } from "./dialogs/backups.js";
import { openModifyDialog } from "./dialogs/modify.js";
import { networkOptionsHTML, loadRemoteNetworks, hasRemoteNetworks } from "./dialogs/networks.js";
import { openVMStacks } from "./dialogs/vm-stacks.js";
import { isLocalIPNetwork, openLocalIPDialog } from "./dialogs/local-ip.js";
import { fetchImageStatus, runImageBuild } from "./dialogs/build-log.js";
import { openRecoverDialog } from "./dialogs/recover.js";
import { openRestoreDialog } from "./dialogs/restore.js";
import { openCleanDialog } from "./dialogs/clean.js";
import { poll } from "./host-sections.js";
import { isAdmin } from "./session.js";
import { ICONS } from "./icons.js";
import { createStacksView } from "./stacks-table.js";
import { steadyRows } from "./steady-rows.js";

const SORT_KEYS = {
  name: (vm) => vm.name.toLowerCase(),
  os: (vm) => vm.os_type,
  status: (vm) => vm.status,
  cpu: (vm) => vmMetrics(vm).cpu,
  ram: (vm) => vmMetrics(vm).mem,
  disk: (vm) => vmMetrics(vm).disk,
  network: (vm) => (vm.network || "Docker").toLowerCase(),
  ip: ipSortKey,
  vncraw: (vm) => vm.vnc_raw_port || 0,
  rdp: (vm) => vm.rdp_port || 0,
  ssh: (vm) => vm.ssh_port || 0,
  autostart: (vm) => (vm.autostart ? 1 : 0),
};

// What a Modify → Save would bring a VM whose container is older than the
// image or its start.sh template (docker.MarkOutdated).
const OUTDATED_TEXT = { image: "the rebuilt image", "start.sh": "the new start.sh" };

function modifyButton(vm, isRunning) {
  const dis = isRunning ? "disabled" : "";
  const outdated = vm.outdated || [];
  if (!outdated.length) {
    const title = isRunning ? "Modify: stop the VM first" : "Modify";
    return `<button data-action="modify" class="icon-btn admin-only" ${dis} title="${title}" aria-label="Modify">${ICONS.modify}</button>`;
  }
  const what = outdated.map((o) => OUTDATED_TEXT[o] || o).join(" and ");
  const title = `Modify → Save to move this VM to ${what}${isRunning ? " (stop it first)" : ""}`;
  return `<button data-action="modify" class="icon-btn admin-only needs-modify" ${dis} title="${title}" aria-label="${title}">${ICONS.modify}<span class="needs-modify-mark" aria-hidden="true">!</span></button>`;
}

// VMs (by vmURL) whose graceful Stop is still waiting for the guest to shut down;
// module-level so a poll() re-render keeps showing "Stopping…".
const stopping = new Set();

// Builds one host-bar + vms-table pair, cloned from #host-section-template
// into sectionEl (see host-sections.js's initSections) — every DOM lookup
// is scoped to sectionEl, not document, so N of these can coexist without
// colliding (sort state, collapse state, and rendered rows are all
// per-instance closures here, never module-level singletons).
// A failed last scheduled backup marks the VM's Backups button.
function backupButtonAttrs(vm) {
  const run = vm.last_backup;
  if (run && run.result === "failed") {
    return `class="backup-failed" title="${escapeHtml(`The last scheduled backup failed: ${run.message}`)}"`;
  }
  return `title="Back up or restore the whole VM"`;
}

export function createHostSection(node, sectionEl) {
  if (node.ssh_host) loadRemoteNetworks(node.name);
  const hostNameEl = sectionEl.querySelector(".host-name");
  const hostOsEl = sectionEl.querySelector(".host-os");
  const hostKernelEl = sectionEl.querySelector(".host-kernel");
  const hostAppEl = sectionEl.querySelector(".host-app");
  const hostOpenEl = sectionEl.querySelector(".host-open");
  const hostCpuEl = sectionEl.querySelector(".host-cpu");
  const hostMemEl = sectionEl.querySelector(".host-mem");
  const hostBackupWarningEl = sectionEl.querySelector(".host-backup-warning");
  const tableToggleBtn = sectionEl.querySelector(".table-toggle");
  const hostBodyEl = sectionEl.querySelector(".host-body");
  const tabsEl = sectionEl.querySelector(".host-tabs");
  const vmsTabBtn = tabsEl.querySelector('[data-tab="vms"]');
  const stacksTabBtn = tabsEl.querySelector('[data-tab="stacks"]');
  const vmsSectionEl = sectionEl.querySelector(".vms-section");
  const stacksSectionEl = sectionEl.querySelector(".stacks-section");
  const statusEl = vmsSectionEl.querySelector(".status");
  const tableEl = vmsSectionEl.querySelector(".vms-table");
  const bodyEl = tableEl.querySelector("tbody");
  const imageStatusTextEl = sectionEl.querySelector(".image-status-text");
  const imageCreateBtn = sectionEl.querySelector(".image-create-btn");
  const imageRebuildBtn = sectionEl.querySelector(".image-rebuild-btn");
  const imageRecoverBtn = sectionEl.querySelector(".image-recover-btn");
  const imageCleanBtn = sectionEl.querySelector(".image-clean-btn");
  const imageRestoreBtn = sectionEl.querySelector(".image-restore-btn");

  // By name until a header is clicked: Docker lists the newest container
  // first, so a Modify (which recreates it) would move the VM to the top.
  let sortColumn = "name";
  let sortAsc = true;
  let lastVMs = []; // this section's own filtered slice — re-sorted on header click without waiting for the next poll

  // Collapses this section's body (tabs, status lines, tables) into just
  // its own host-bar. Independent of the renderers' own status/table
  // hidden toggling — hiding the wrapper hides whatever is currently
  // shown, and a poll() re-render never touches hostBodyEl so a collapsed
  // host stays collapsed across polls.
  // Kept per host in this browser, so a Reload or restart keeps it folded.
  const collapsedKey = `godockerhv.collapsed.${node.name}`;
  function setCollapsed(collapsed) {
    tableToggleBtn.setAttribute("aria-expanded", String(!collapsed));
    hostBodyEl.hidden = collapsed;
    if (collapsed) localStorage.setItem(collapsedKey, "1");
    else localStorage.removeItem(collapsedKey);
  }
  tableToggleBtn.addEventListener("click", () => {
    setCollapsed(tableToggleBtn.getAttribute("aria-expanded") !== "false");
  });
  if (localStorage.getItem(collapsedKey)) setCollapsed(true);

  // Image build/rebuild — Create is only enabled when this node's image
  // doesn't exist yet, Rebuild only once it does. Runs once at section
  // creation (see the call at the bottom of this function) and again
  // after a build finishes; no periodic re-check on every 3s poll tick.
  let imageKnown = false;
  async function refreshImageStatus() {
    let status;
    try {
      status = await fetchImageStatus(node);
    } catch (_) {
      return; // non-critical — leave the last-known state showing
    }
    imageKnown = true;
    imageCreateBtn.disabled = status.exists;
    imageCreateBtn.title = status.exists ? "The image exists: Rebuild updates it" : "Build the VM image on this host";
    imageRebuildBtn.disabled = !status.exists;
    imageRebuildBtn.title = status.exists ? "Build the image again with the latest updates" : "Nothing to rebuild yet: Create builds the image";
    imageStatusTextEl.textContent = status.exists
      ? `debian13-hypervisor — last rebuilt ${status.age_days} day(s) ago`
      : "debian13-hypervisor — not built yet";
  }

  async function triggerBuild() {
    imageCreateBtn.disabled = true;
    imageRebuildBtn.disabled = true;
    await runImageBuild(node);
    refreshImageStatus();
  }
  imageCreateBtn.addEventListener("click", triggerBuild);
  imageRebuildBtn.addEventListener("click", triggerBuild);

  function updateRecoverBadge(orphans) {
    imageRecoverBtn.disabled = orphans.length === 0;
    imageRecoverBtn.textContent = orphans.length ? `Recover (${orphans.length})` : "Recover";
    imageRecoverBtn.title = orphans.length
      ? "VMs whose folder is here but whose container is gone: recreate them"
      : "Nothing to recover: every VM folder here has its container";
  }
  imageRecoverBtn.addEventListener("click", () => openRecoverDialog(node));

  imageCleanBtn.addEventListener("click", () => openCleanDialog(node));
  imageRestoreBtn.addEventListener("click", () => openRestoreDialog(node));

  refreshImageStatus();

  function updateSortIndicators() {
    tableEl.querySelectorAll("thead th[data-sort]").forEach((th) => {
      if (th.dataset.sort === sortColumn) {
        th.setAttribute("aria-sort", sortAsc ? "ascending" : "descending");
      } else {
        th.removeAttribute("aria-sort");
      }
    });
  }

  tableEl.querySelectorAll("thead th[data-sort]").forEach((th) => {
    th.addEventListener("click", () => {
      const col = th.dataset.sort;
      sortAsc = sortColumn === col ? !sortAsc : true;
      sortColumn = col;
      updateSortIndicators();
      renderRows(lastVMs);
    });
  });
  updateSortIndicators();

  async function startVM(vm) {
    const name = vm.name;
    try {
      await callAPI(vmURL(vm, "/start"), { method: "POST" });
    } catch (err) {
      showAlert(`Failed to start ${name}: ${err.message}`);
    }
    poll();
  }

  async function stopVM(vm, force) {
    const name = vm.name;
    if (force && !(await askConfirm(`The guest is not shut down: like pulling the power cord. Use it only when Stop doesn't work.`, { title: `Force stop ${name}?`, ok: "Force stop", danger: true }))) return;
    if (!force) stopping.add(vmURL(vm));
    poll();
    try {
      await callAPI(vmURL(vm, "/stop", force ? { force: "true" } : {}), { method: "POST" });
    } catch (err) {
      showAlert(`Failed to stop ${name}: ${err.message}`);
    } finally {
      if (!force) stopping.delete(vmURL(vm));
    }
    poll();
  }

  async function setAutostart(vm, enabled) {
    const name = vm.name;
    try {
      await callAPI(vmURL(vm, "/autostart"), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ enabled }),
      });
    } catch (err) {
      showAlert(`Failed to update autostart for ${name}: ${err.message}`);
      poll();
    }
  }

  // Service mode goes through this app's own console proxy (HTTPS, login);
  // desktop mode keeps the direct link, so an open console doesn't depend
  // on the dashboard tab that quits the app when it closes.
  // The console page (static/console.html) opens noVNC and answers its
  // password prompt itself.
  function openVNC(vm) {
    window.open(`/static/console.html?${new URLSearchParams({ vm: vm.name, node: vm.node })}`, "_blank");
  }

  // Changes an existing (stopped) VM's network assignment, reverting the
  // dropdown if the backend rejects it (e.g. the VM is running).
  async function setVMNetwork(vm, network, selectEl) {
    const name = vm.name;
    const prevVM = lastVMs.find((v) => v.name === name);
    const prev = (prevVM && prevVM.network) || "Docker";
    if (isLocalIPNetwork(network)) {
      const saved = await openLocalIPDialog(vm);
      if (!saved) selectEl.value = prev;
      poll();
      return;
    }
    try {
      await callAPI(vmURL(vm, "/network"), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ network }),
      });
    } catch (err) {
      showAlert(`Failed to change network for ${name}: ${err.message}`);
      selectEl.value = prev;
      return;
    }
    poll();
  }

  // The VM's stack networks, each marked when its stack is not running;
  // an admin gets the button that changes them once the host has a
  // compose stack.
  function stacksStat(vm) {
    const links = vm.stack_links || [];
    const composeStacks = hostStacks.filter((st) => st.compose && !st.helper);
    if (!links.length && !(isAdmin() && composeStacks.length && !isLocalIPNetwork(vm.network))) return "";
    const marks = links
      .map((l) => {
        const st = hostStacks.find((x) => x.name === l.stack);
        const up = st && st.state !== "down" && st.state !== "stopped";
        const title = up
          ? `On ${l.network}: containers are <service>.${l.network} from the guest`
          : `Stack ${l.stack} is not running: the VM joins its network when it is deployed`;
        return `<span class="stack-link${up ? "" : " stack-link-down"}" title="${escapeHtml(title)}">↔ ${escapeHtml(l.stack)}${up ? "" : " ⚠"}</span>`;
      })
      .join(" ");
    const ports = (vm.stack_ports || []).length ? ` <span class="dim-cell" title="Guest ports open to the stacks besides 22 and 3389">+${vm.stack_ports.join(", ")}</span>` : "";
    const btn = isAdmin() ? ` <button type="button" class="link-btn" data-action="stacks" title="Put the VM on a stack's network">${links.length ? "Change…" : "Join a stack…"}</button>` : "";
    return `<span class="stat stat-stacks"><span class="stat-label">Stacks</span> ${marks || ""}${ports}${btn}</span>`;
  }

  const drawRows = steadyRows(bodyEl, () => fillRows(lastVMs));

  function renderRows(vms) {
    lastVMs = vms;
    drawRows();
  }

  function fillRows(vms) {
    if (sortColumn) {
      const key = SORT_KEYS[sortColumn];
      vms = [...vms].sort((a, b) => {
        const va = key(a);
        const vb = key(b);
        if (va < vb) return sortAsc ? -1 : 1;
        if (va > vb) return sortAsc ? 1 : -1;
        return SORT_KEYS.name(a) < SORT_KEYS.name(b) ? -1 : SORT_KEYS.name(a) > SORT_KEYS.name(b) ? 1 : 0;
      });
    }
    if (vms.length === 0) {
      statusEl.hidden = false;
      statusEl.textContent = "No VMs found.";
      tableEl.hidden = true;
      return;
    }
    statusEl.hidden = true;
    tableEl.hidden = false;
    bodyEl.innerHTML = "";
    for (const vm of vms) {
      const tr = document.createElement("tr");

      // Fixed button layout regardless of state — only enabled/disabled
      // toggles, never hidden/reordered, so the positions stay the same for
      // muscle memory (user feedback: a moving button set invites mis-clicks).
      const isRunning = vm.status === "running";
      const isUp = !isOff(vm.status); // also paused or restarting
      const dis = (cond) => (cond ? "disabled" : "");

      const alloc = vm.allocation || {};
      // cpu_percent from Docker is core-equivalents used * 100 (100% = one full
      // host core saturated), independent of the VM's own vCPU count. Normalize
      // against the VM's allocated cores*threads so the bar reads 0-100% of
      // what the VM was actually given, not of the host's total capacity.
      const metrics = vmMetrics(vm);
      const cpu = metrics.cpu;
      const memUsedMB = vm.mem_used_mb || 0;
      // Compare live memory usage against what the wizard actually assigned
      // to the VM (allocation.ram_alloc_mb), not Docker's cgroup memory limit
      // (mem_limit_mb) — with no explicit container memory cap set, that
      // limit defaults to ~the host's total RAM, which isn't a meaningful
      // "how full is what we gave it" denominator.
      const ramAllocMB = alloc.ram_alloc_mb || 0;
      const memPercent = metrics.mem * 100;

      const addr = vmAddress(vm, node);

      tr.classList.add("vm-row");
      tr.dataset.key = vm.name;
      tr.classList.toggle("high-load", isRunning && cpu > 80);

      const cpuInfo = alloc.cores
        ? `<span title="${alloc.cores} cores × ${alloc.threads} threads">${alloc.cores * alloc.threads} vCPU</span>`
        : "<span>—</span>";
      const cpuCell = isRunning
        ? `${cpuInfo} ${buildProgressBar(cpu)} <span>${cpu.toFixed(1)}%</span>`
        : `${cpuInfo} ${buildProgressBar(0)} <span></span>`;
      const allocGB = ramAllocMB ? mbToGB(ramAllocMB) : "?";
      // Memory is always the guest's own figure and Host mem always what
      // QEMU holds on the host, so the columns keep one meaning and a
      // stopped VM shows the same slots empty.
      const ramCell = isRunning && metrics.memGuest
        ? `<span title="Reported by the guest (balloon driver): used without its reclaimable cache">${mbToGB(vm.guest_mem_used_mb)} of ${mbToGB(vm.guest_mem_total_mb)} GB</span> ${buildProgressBar(memPercent)} <span>${Math.round(memPercent)}%</span>`
        : isRunning
        ? `<span title="No report from the guest: install virtio-win guest tools (Balloon service) in Windows">? of ${allocGB} GB</span> ${buildProgressBar(0)} <span></span>`
        : `<span>${allocGB} GB</span> ${buildProgressBar(0)} <span></span>`;
      const hostMemPercent = ramAllocMB ? (memUsedMB / ramAllocMB) * 100 : 0;
      const hostMemCell = isRunning
        ? `<span>${mbToGB(memUsedMB)} GB</span> ${buildProgressBar(hostMemPercent, { muted: true })} <span>${Math.round(hostMemPercent)}%</span>`
        : `<span></span> ${buildProgressBar(0, { muted: true })} <span></span>`;

      const disks = alloc.disks || [];
      const diskCell = disks.length
        ? disks
            .map((d) => {
              const pct = d.alloc_mb ? (d.used_mb / d.alloc_mb) * 100 : 0;
              return `${escapeHtml(d.label)} ${mbToGB(d.used_mb)} of ${mbToGB(d.alloc_mb)} GB ${buildProgressBar(pct)} ${Math.round(pct)}%`;
            })
            .join(" &nbsp;&nbsp; ")
        : "—";

      tr.innerHTML = `
        <td class="name-cell" title="${escapeHtml(vm.name)}${vm.cluster ? ` — a node of Kubernetes cluster ${escapeHtml(vm.cluster)}` : ""}">${escapeHtml(vm.name)}</td>
        <td>${escapeHtml(vm.os_type)}${vm.cluster ? `<span class="vm-cluster-mark" title="A node of Kubernetes cluster ${escapeHtml(vm.cluster)} (Clusters)">k8s</span>` : ""}</td>
        <td class="status-${vm.status}"><span class="status-badge status-badge-${vm.status}">${vm.status}</span></td>
        <td class="mono-cell"><select data-action="network" ${dis(isUp || !isAdmin())} title="${!isAdmin() ? "Only an admin can change the network" : isUp ? "Stop the VM first to change its network" : "Network"}">${networkOptionsHTML(vm.network, node)}</select></td>
        <td class="mono-cell" title="${escapeHtml(addr.title)}">${escapeHtml(addr.text)}</td>
        <td class="mono-cell">${vm.vnc_raw_port ? `<button type="button" class="port-link" data-action="vnc-password" title="Port for a VNC client (e.g. Remmina): click for the VM's VNC password">${vm.vnc_raw_port}</button>` : "—"}</td>
        <td>${portCell(vm.rdp_port)}</td>
        <td>${portCell(vm.ssh_port)}</td>
        <td class="autostart-cell"><input type="checkbox" data-action="autostart" ${vm.autostart ? "checked" : ""} ${dis(!isAdmin())} title="${isAdmin() ? "Start with its host" : "Only an admin can change autostart"}"></td>
        <td>
          <div class="actions-cell">
            <span class="actions-group">
              <button data-action="start" class="icon-btn start-btn" ${dis(isUp)} title="${isUp ? "Start: already running" : "Start"}" aria-label="Start">${ICONS.start}</button>
              <button data-action="stop" class="icon-btn stop-btn${stopping.has(vmURL(vm)) ? " busy" : ""}" ${dis(!isUp || stopping.has(vmURL(vm)))} title="${stopping.has(vmURL(vm)) ? "Stopping…" : isUp ? "Stop: shut down the guest OS (ACPI power button), up to 170 s" : "Stop: not running"}" aria-label="Stop">${ICONS.stop}</button>
              <button data-action="force-stop" class="icon-btn force-stop-btn" ${dis(!isUp)} title="${isUp ? "Force stop: quit the VM at once, without shutting the guest down" : "Force stop: not running"}" aria-label="Force stop">${ICONS.forceStop}</button>
            </span>
            <span class="actions-group">
              <button data-action="snapshots" ${dis(isUp)} title="${isUp ? "Snapshots: stop the VM first" : "Snapshots of the VM's disks"}">Snapshots</button>
              <button data-action="backups" ${backupButtonAttrs(vm)}>Backups</button>
              <button data-action="log" class="icon-btn" title="Log: output of start.sh and QEMU" aria-label="Log">${ICONS.log}</button>
            </span>
            <span class="actions-group">
              <button data-action="vnc" ${dis(!isRunning || !vm.vnc_port)} title="${!isRunning ? "noVNC: start the VM first" : vm.vnc_port ? "Open the console in the browser" : "noVNC: this VM has no console port"}">noVNC</button>
            </span>
            ${modifyButton(vm, isUp)}
            <button data-action="delete" class="icon-btn delete-btn admin-only" title="Delete" aria-label="Delete">${ICONS.delete}</button>
          </div>
        </td>
      `;

      tr.querySelector('[data-action="start"]').addEventListener("click", () => startVM(vm));
      tr.querySelector('[data-action="stop"]').addEventListener("click", () => stopVM(vm, false));
      tr.querySelector('[data-action="force-stop"]').addEventListener("click", () => stopVM(vm, true));
      tr.querySelector('[data-action="vnc"]').addEventListener("click", () => openVNC(vm));
      tr.querySelector('[data-action="vnc-password"]')?.addEventListener("click", () => showVNCPassword(vm));
      tr.querySelector('[data-action="log"]').addEventListener("click", () => openVMLog(vm));
      tr.querySelector('[data-action="snapshots"]').addEventListener("click", () => openSnapshotsDialog(vm));
      tr.querySelector('[data-action="backups"]').addEventListener("click", () => openBackupsDialog(vm));
      tr.querySelector('[data-action="modify"]').addEventListener("click", () => openModifyDialog(vm));
      tr.querySelector('[data-action="delete"]').addEventListener("click", () => openDeleteDialog(vm));
      tr.querySelector('[data-action="autostart"]').addEventListener("change", (e) => setAutostart(vm, e.target.checked));
      tr.querySelector('[data-action="network"]').addEventListener("change", (e) => setVMNetwork(vm, e.target.value, e.target));

      bodyEl.appendChild(tr);

      // A second row per VM — CPU/Memory/Disk moved here (out of the main
      // row) once the table started reading as too dense with everything on
      // one line (user feedback, 2026-07-22).
      const statsRow = document.createElement("tr");
      statsRow.classList.add("vm-stats-row");
      statsRow.dataset.key = `${vm.name}/stats`;
      statsRow.classList.toggle("high-load", isRunning && cpu > 80);
      statsRow.innerHTML = `
        <td colspan="10">
          <div class="stats-cell">
            <span class="stat stat-cpu"><span class="stat-label">CPU</span> ${cpuCell}</span>
            <span class="stat stat-mem"><span class="stat-label" title="Memory in use as the guest sees it, without its reclaimable cache">RAM</span> ${ramCell}</span>
            <span class="stat stat-host" title="What QEMU holds on the host for this VM; Windows touches all its RAM at boot, free-page reporting hands some back"><span class="stat-label">On host</span> ${hostMemCell}</span>
            <span class="stat"><span class="stat-label">Disk</span> ${diskCell}</span>
            ${stacksStat(vm)}
          </div>
        </td>
      `;
      statsRow.querySelector('[data-action="stacks"]')?.addEventListener("click", () => openVMStacks(vm, hostStacks, poll));
      bodyEl.appendChild(statsRow);
    }
  }

  // VMs / Stacks tabs. An admin always has them (Stacks is where a Stacks
  // folder is set and stacks are made); an operator only once the host has
  // a container besides our helpers. The last tab is kept per host in this
  // browser.
  const stacksView = createStacksView(node, stacksSectionEl);
  const tabKey = `godockerhv.tab.${node.name}`;
  let hasStacks = false;
  let hostStacks = [];
  function showTab(tab) {
    if (tab === "stacks" && tabsEl.hidden) tab = "vms";
    vmsTabBtn.setAttribute("aria-selected", String(tab === "vms"));
    stacksTabBtn.setAttribute("aria-selected", String(tab === "stacks"));
    vmsSectionEl.hidden = tab !== "vms";
    stacksSectionEl.hidden = tab !== "stacks";
  }
  for (const btn of [vmsTabBtn, stacksTabBtn]) {
    btn.addEventListener("click", () => {
      localStorage.setItem(tabKey, btn.dataset.tab);
      showTab(btn.dataset.tab);
    });
  }
  function setTabCount(btn, count, running) {
    btn.querySelector(".tab-count").innerHTML = `${count}${running ? ` <span class="tab-running" title="Something here is running">●</span>` : ""}`;
  }

  function renderStacks(allStacks) {
    const stacks = allStacks.filter((s) => s.node === node.name);
    hostStacks = stacks;
    const own = stacks.filter((s) => !s.helper);
    hasStacks = own.length > 0;
    tabsEl.hidden = !hasStacks && !isAdmin();
    setTabCount(stacksTabBtn, own.length, own.some((s) => s.state !== "stopped" && s.state !== "down"));
    showTab(localStorage.getItem(tabKey) || "vms");
    stacksView.renderRows(stacks);
  }

  function renderVMs(allVMs) {
    const vms = allVMs.filter((vm) => vm.node === node.name);
    setTabCount(vmsTabBtn, vms.length, vms.some((vm) => vm.status === "running"));
    renderRows(vms);
    const failed = vms.filter((vm) => vm.last_backup && vm.last_backup.result === "failed").map((vm) => vm.name);
    hostBackupWarningEl.hidden = failed.length === 0;
    hostBackupWarningEl.textContent = `⚠ Backup failed: ${failed.join(", ")}`;
    hostBackupWarningEl.title = "The last scheduled backup of these VMs failed; open Backups on the VM for the reason";
  }

  function showError(message) {
    statusEl.hidden = false;
    statusEl.textContent = message;
    tableEl.hidden = true;
  }

  async function pollHost() {
    let info;
    try {
      info = await callAPIJSON(`/api/host?node=${encodeURIComponent(node.name)}`, POLL);
    } catch (_) {
      return; // non-critical — leave the last-known values showing
    }
    // The host answers: ask again for what failed while it did not.
    if (node.ssh_host && !hasRemoteNetworks(node.name)) loadRemoteNetworks(node.name);
    if (!imageKnown) refreshImageStatus();
    stacksView.loadMissing();
    hostNameEl.textContent = info.hostname;
    hostOsEl.textContent = hostOsEl.title = info.os_name;
    hostKernelEl.textContent = hostKernelEl.title = `kernel ${info.kernel}`;
    showAppVersion(info.app_version);
    showAppLink(info.app_url);
    hostCpuEl.innerHTML = `<span class="host-stat-label">CPU ${info.cpu_cores}c</span> ${buildProgressBar(info.cpu_percent, { width: 100 })} <span class="host-stat-pct">${info.cpu_percent.toFixed(1)}%</span>`;
    const memPercent = info.mem_total_mb ? (info.mem_used_mb / info.mem_total_mb) * 100 : 0;
    hostMemEl.innerHTML = `<span class="host-stat-label">Mem ${mbToGB(info.mem_used_mb)} / ${mbToGB(info.mem_total_mb)} GB</span> ${buildProgressBar(memPercent, { width: 100 })} <span class="host-stat-pct">${Math.round(memPercent)}%</span>`;
  }

  // A remote host's own GODockerHV: Local IP there runs its binary, so a
  // version other than this app's is worth seeing.
  // Every host bar shows the GODockerHV on that host the same way; for the
  // local one that is this app.
  function showAppVersion(version) {
    const mine = document.getElementById("app-version").textContent.trim();
    if (!node.ssh_host) version = mine;
    if (!version) return;
    hostAppEl.hidden = false;
    hostAppEl.classList.toggle("host-app-differs", version !== mine);
    if (version === "none") {
      hostAppEl.textContent = "no GODockerHV";
      hostAppEl.title = "GODockerHV is not installed on this host: Docker and custom networks only";
      return;
    }
    hostAppEl.textContent = `GODockerHV ${version}`;
    hostAppEl.title = !node.ssh_host
      ? "This app"
      : version === mine
      ? "GODockerHV installed on this host, same version as this app"
      : `GODockerHV installed on this host; this app is ${mine}`;
  }

  // Things only that host's own GODockerHV can do (e.g. "Local network")
  // are one click away. Its certificate is self-signed: the browser asks
  // once.
  function showAppLink(url) {
    hostOpenEl.hidden = !url;
    if (!url) return;
    hostOpenEl.href = url;
    hostOpenEl.title = `Open this host's own GODockerHV (${url}) in a new tab; log in there`;
  }

  return { node, renderVMs, renderStacks, pollHost, showError, updateRecoverBadge };
}
