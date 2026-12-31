// The Stacks tab of a host: containers that are not VMs, grouped by
// compose project (a lone container is a stack of one). Our stacks are the
// folders in the host's Stacks folder: run through docker compose, and an
// operator may start, stop, update and roll them back. Everything else is
// "not ours": an admin may start/stop it, nobody may change it. Our
// helpers are listed but have no buttons.
import { showAlert, ask, askText } from "./dialogs/notice.js";
import { callAPI, callAPIJSON } from "./api.js";
import { escapeHtml, isOff } from "./format.js";
import { steadyRows } from "./steady-rows.js";
import { ICONS } from "./icons.js";
import { openContainerLog } from "./dialogs/vm-log.js";
import { runComposeLog } from "./dialogs/compose-log.js";
import { openNewStack, openEditStack } from "./dialogs/stack-editor.js";
import { openCleanDialog } from "./dialogs/clean.js";
import { poll, lastVMs } from "./host-sections.js";
import { isAdmin } from "./session.js";

const SORT_KEYS = {
  name: (s) => s.name.toLowerCase(),
  status: (s) => s.state,
  containers: (s) => s.containers.length,
  cpu: (s) => sum(s.containers, "cpu_percent"),
  ram: (s) => sum(s.containers, "mem_used_mb"),
};

const QUIET_ACTIONS = ["start", "stop", "restart"];
const OTHER_KEY = "group:other";

function sum(list, field) {
  return list.reduce((t, c) => t + (c[field] || 0), 0);
}

function portsText(ports) {
  if (!ports || !ports.length) return "—";
  return ports.map((p) => `${p.public}→${p.private}${p.type === "udp" ? "/udp" : ""}`).join(", ");
}

function memText(mb) {
  if (!mb) return "";
  return mb >= 1024 ? `${(mb / 1024).toFixed(1)} GB` : `${mb} MB`;
}

function cpuText(pct, running) {
  return running ? `${(pct || 0).toFixed(1)}%` : "";
}

// Every container's ports at the stack level, each mapping once.
function stackPorts(stack) {
  const seen = new Set();
  const out = [];
  for (const c of stack.containers) {
    for (const p of c.ports || []) {
      const key = `${p.public}/${p.type}`;
      if (!seen.has(key)) {
        seen.add(key);
        out.push(p);
      }
    }
  }
  return out.sort((a, b) => a.public - b.public);
}

function badgesHTML(stack) {
  const all = new Set(stack.containers.flatMap((c) => c.badges || []));
  if (!all.size) return "";
  const text = [...all].join(", ");
  return ` <span class="stack-badge" title="Gives the containers the host itself (${escapeHtml(text)}): only for software you trust">⚠ ${escapeHtml(text)}</span>`;
}

function statusBadge(state) {
  const cls = state === "stopped" ? "exited" : state;
  return `<span class="status-badge status-badge-${escapeHtml(cls)}">${escapeHtml(state)}</span>`;
}

export function createStacksView(node, rootEl) {
  const statusEl = rootEl.querySelector(".status");
  const tableEl = rootEl.querySelector("table");
  const bodyEl = tableEl.querySelector("tbody");
  const folderTextEl = rootEl.querySelector(".stacks-folder-text");
  const folderBtn = rootEl.querySelector(".stacks-folder-btn");
  const newBtn = rootEl.querySelector(".stack-new-btn");
  rootEl.querySelector(".stacks-clean-btn").addEventListener("click", () => openCleanDialog(node));

  let sortColumn = "name";
  let sortAsc = true;
  let lastStacks = [];
  let folder = { folder: "", suggested: "", compose: "" };
  const expanded = new Set();
  const busy = new Set();
  const q = `?node=${encodeURIComponent(node.name)}`;

  function updateSortIndicators() {
    tableEl.querySelectorAll("thead th[data-sort]").forEach((th) => {
      if (th.dataset.sort === sortColumn) th.setAttribute("aria-sort", sortAsc ? "ascending" : "descending");
      else th.removeAttribute("aria-sort");
    });
  }
  tableEl.querySelectorAll("thead th[data-sort]").forEach((th) => {
    th.addEventListener("click", () => {
      const col = th.dataset.sort;
      sortAsc = sortColumn === col ? !sortAsc : true;
      sortColumn = col;
      updateSortIndicators();
      renderRows(lastStacks);
    });
  });
  updateSortIndicators();

  // --- Stacks folder ---------------------------------------------------

  let folderKnown = false;
  async function loadFolder() {
    try {
      folder = await callAPIJSON(`/api/stacks-folder${q}`);
    } catch (_) {
      return; // leave the last-known state
    }
    folderKnown = true;
    renderFolder();
    renderRows(lastStacks);
  }

  function renderFolder() {
    let text = folder.folder ? `Stacks folder ${folder.folder}` : "No Stacks folder yet: set one to create stacks on this host.";
    if (!folder.compose) text += " · docker compose is not installed on this host (package docker-compose-plugin)";
    folderTextEl.textContent = text;
    folderBtn.textContent = folder.folder ? "Change folder…" : "Set Stacks folder…";
    newBtn.disabled = !folder.folder || !folder.compose;
    newBtn.title = !folder.folder
      ? "Set a Stacks folder first"
      : !folder.compose
      ? "Install docker compose on this host first"
      : "Create a stack: a compose file in its own folder";
  }

  folderBtn.addEventListener("click", async () => {
    const dir = await askText(
      "Each stack is a subfolder here with its compose.yaml and its data (./data). Put it on a data disk, not the system disk. The folder is created if it doesn't exist.",
      { title: `Stacks folder on ${node.name}`, ok: "Save", value: folder.folder || folder.suggested }
    );
    if (dir === null || !dir.trim()) return;
    try {
      await callAPI("/api/stacks-folder", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ node: node.name, folder: dir.trim() }),
      });
    } catch (err) {
      showAlert(`Failed to set the Stacks folder: ${err.message}`);
      return;
    }
    await loadFolder();
    poll();
  });
  newBtn.addEventListener("click", () => openNewStack(node));

  // --- Actions -----------------------------------------------------------

  async function quietly(url, label, key) {
    busy.add(key);
    renderRows(lastStacks);
    try {
      await callAPI(url, { method: "POST" });
    } catch (err) {
      showAlert(`Failed to ${label}:\n\n${err.message}`);
    } finally {
      busy.delete(key);
    }
    poll();
  }

  // Not ours: a compose stack through /api/stacks (all its containers), a
  // lone container through /api/containers.
  function act(kind, name, action, key) {
    return quietly(`/api/${kind}/${encodeURIComponent(name)}/${action}${q}`, `${action} ${name}`, key);
  }

  // Ours, through docker compose. Start/Stop/Restart are quick and quiet;
  // the rest shows compose's output.
  async function compose(name, action, key) {
    const url = `/api/compose/${encodeURIComponent(name)}/${action}${q}`;
    if (QUIET_ACTIONS.includes(action)) return quietly(url, `${action} ${name}`, key);
    const titles = { deploy: "Deploy", update: "Update", rollback: "Roll back", down: "Take down" };
    await runComposeLog(`${titles[action]} ${name}`, url);
    poll();
  }

  async function removeStack(stack) {
    const choice = await ask(
      `Take down: its containers and networks are removed; the folder ${folder.folder}/${stack.name} with compose.yaml and the data stays, and Deploy brings it back.\n\nDelete: the same, and the folder with ALL its data is deleted for good.`,
      {
        title: `Remove stack ${stack.name}?`,
        buttons: [
          { label: "Cancel", value: null },
          { label: "Take down", value: "down" },
          { label: "Delete with data", value: "delete", danger: true },
        ],
      }
    );
    if (choice === "down") {
      await compose(stack.name, "down");
    } else if (choice === "delete") {
      await runComposeLog(`Delete ${stack.name}`, `/api/compose/${encodeURIComponent(stack.name)}${q}`, { method: "DELETE" });
      poll();
    }
  }

  // --- Rows --------------------------------------------------------------

  function startStopButtons({ running, someRunning, key, what, adminOnly, startTitle }) {
    const isBusy = busy.has(key);
    const dis = (cond) => (cond || isBusy ? "disabled" : "");
    const why = isBusy ? "Working…" : null;
    const cls = adminOnly ? " admin-only" : "";
    return `
        <span class="actions-group">
          <button data-action="start" class="icon-btn start-btn${cls}" ${dis(running)} title="${why || (running ? `Start: ${what} already running` : startTitle || "Start")}" aria-label="Start">${ICONS.start}</button>
          <button data-action="stop" class="icon-btn stop-btn${cls}${isBusy ? " busy" : ""}" ${dis(!someRunning)} title="${why || (someRunning ? "Stop" : "Stop: not running")}" aria-label="Stop">${ICONS.stop}</button>
          <button data-action="restart" class="icon-btn${cls}" ${dis(!someRunning)} title="${why || (someRunning ? "Restart" : "Restart: not running")}" aria-label="Restart">${ICONS.restart}</button>
        </span>`;
  }

  function logButton(enabled) {
    return `<button data-action="log" class="icon-btn" ${enabled ? "" : "disabled"} title="${enabled ? "Log: the containers' output" : "Log: no containers"}" aria-label="Log">${ICONS.log}</button>`;
  }

  function wire(tr, handlers) {
    for (const [action, fn] of Object.entries(handlers)) {
      tr.querySelector(`[data-action="${action}"]`)?.addEventListener("click", fn);
    }
  }

  function ownActions(stack, key) {
    const down = stack.state === "down";
    const someRunning = !down && stack.state !== "stopped";
    // A stack that is down has no containers: ▶ deploys it, which only an
    // admin may do.
    const startOff = stack.state === "running" || (down && !isAdmin());
    return `
      <div class="actions-cell">
        ${startStopButtons({ running: startOff, someRunning, key, what: "every container", startTitle: down ? "Deploy: create and start its containers" : "Start" })}
        <span class="actions-group">
          <button data-action="update" ${down ? "disabled" : ""} title="${down ? "Update: deploy it first" : "Pull newer images and recreate what changed; the current images are kept for Rollback"}">Update</button>
          <button data-action="rollback" ${stack.has_rollback ? "" : "disabled"} title="${stack.has_rollback ? "Back to the images it ran before the last Update" : "Rollback: available after an Update"}">Rollback</button>
          ${logButton(stack.containers.length > 0)}
        </span>
        <button data-action="edit" class="icon-btn admin-only" title="Edit compose.yaml" aria-label="Edit">${ICONS.modify}</button>
        <button data-action="delete" class="icon-btn delete-btn admin-only" title="Take down or delete" aria-label="Delete">${ICONS.delete}</button>
      </div>`;
  }

  // This host's VMs on a stack's network.
  function stackVMs(stack) {
    if (!stack.compose) return [];
    return lastVMs.filter((v) => v.node === node.name && (v.stack_links || []).some((l) => l.stack === stack.name));
  }

  function stackRow(stack) {
    const tr = document.createElement("tr");
    tr.classList.add("stack-row");
    const key = `stack:${stack.name}`;
    tr.dataset.key = key;
    const vms = stackVMs(stack);
    const canOpen = (stack.compose || stack.helper) && stack.containers.length + vms.length > 0;
    const open = expanded.has(key);
    const lone = !stack.compose && !stack.helper ? stack.containers[0] : null;
    const toggle = canOpen
      ? `<button type="button" class="row-toggle" data-action="toggle" aria-expanded="${open}" title="${open ? "Hide" : "Show"} its containers">▾</button>`
      : `<span class="row-toggle-spacer"></span>`;
    const anyRunning = stack.containers.some((c) => c.state === "running");
    const vmCount = vms.length ? ` <span class="stack-link" title="On its network: ${escapeHtml(vms.map((v) => v.name).join(", "))}">+ ${vms.length} VM</span>` : "";
    const count = lone ? `<span class="dim-cell" title="${escapeHtml(lone.image)}">${escapeHtml(lone.image)}</span>` : `${stack.containers.length}${vmCount}`;
    let actions;
    if (stack.helper) {
      actions = `<span class="dim-cell" title="Used by GODockerHV itself: it cannot be started or stopped here">Locked</span>`;
    } else if (stack.ours) {
      actions = ownActions(stack, key);
    } else {
      actions = `<div class="actions-cell">${startStopButtons({
        running: stack.state === "running",
        someRunning: stack.state !== "stopped",
        key,
        what: stack.compose ? "every container" : "it",
        adminOnly: true,
      })}${logButton(true)}</div>`;
    }
    tr.innerHTML = `
      <td class="name-cell" title="${escapeHtml(stack.name)}">${toggle}${escapeHtml(stack.name)}${badgesHTML(stack)}</td>
      <td>${statusBadge(stack.state)}</td>
      <td class="name-cell">${count}</td>
      <td class="mono-cell ports-cell">${stack.helper ? "" : escapeHtml(portsText(stackPorts(stack)))}</td>
      <td class="mono-cell">${stack.helper ? "" : cpuText(sum(stack.containers, "cpu_percent"), anyRunning)}</td>
      <td class="mono-cell">${stack.helper ? "" : memText(sum(stack.containers, "mem_used_mb"))}</td>
      <td>${actions}</td>
    `;
    tr.querySelector(".row-toggle")?.addEventListener("click", () => toggleKey(key));
    const log = () => openContainerLog(node.name, stack.containers.map((c) => c.name), stack.name);
    if (stack.ours) {
      wire(tr, {
        start: () => compose(stack.name, stack.state === "down" ? "deploy" : "start", key),
        stop: () => compose(stack.name, "stop", key),
        restart: () => compose(stack.name, "restart", key),
        update: () => compose(stack.name, "update", key),
        rollback: () => compose(stack.name, "rollback", key),
        log,
        edit: () => openEditStack(node, stack.name),
        delete: () => removeStack(stack),
      });
    } else if (!stack.helper) {
      const run = (a) => () => (lone ? act("containers", lone.name, a, key) : act("stacks", stack.name, a, key));
      wire(tr, { start: run("start"), stop: run("stop"), restart: run("restart"), log });
    }
    return tr;
  }

  function containerRow(stack, c) {
    const tr = document.createElement("tr");
    tr.classList.add("container-row");
    const key = `container:${c.name}`;
    tr.dataset.key = key;
    const running = c.state === "running";
    const up = !isOff(c.state);
    const actions = stack.helper
      ? ""
      : `<div class="actions-cell">${startStopButtons({ running, someRunning: up, key, what: "it", adminOnly: true })}${logButton(true)}</div>`;
    tr.innerHTML = `
      <td class="name-cell sub-name" title="${escapeHtml(c.name)}">${escapeHtml(c.service || c.name)}</td>
      <td><span class="status-badge status-badge-${escapeHtml(c.state)}" title="${escapeHtml(c.status)}">${escapeHtml(c.state)}</span></td>
      <td class="name-cell dim-cell" title="${escapeHtml(c.image)}">${escapeHtml(c.image)}</td>
      <td class="mono-cell ports-cell">${escapeHtml(portsText(c.ports))}</td>
      <td class="mono-cell">${stack.helper ? "" : cpuText(c.cpu_percent, running)}</td>
      <td class="mono-cell">${stack.helper ? "" : memText(c.mem_used_mb)}</td>
      <td>${actions}</td>
    `;
    if (!stack.helper) {
      const run = (a) => () => act("containers", c.name, a, key);
      wire(tr, { start: run("start"), stop: run("stop"), restart: run("restart"), log: () => openContainerLog(node.name, [c.name], c.name) });
    }
    return tr;
  }

  // A VM on the stack's network: how the stack reaches it. Started and
  // stopped in the VMs tab.
  function vmMemberRow(stack, v) {
    const tr = document.createElement("tr");
    tr.classList.add("container-row");
    const link = v.stack_links.find((l) => l.stack === stack.name);
    const ports = [22, 3389, ...(v.stack_ports || [])].join(", ");
    tr.innerHTML = `
      <td class="name-cell sub-name" title="VM ${escapeHtml(v.name)}, on ${escapeHtml(link.network)}">${escapeHtml(v.name)}</td>
      <td><span class="status-badge status-badge-${escapeHtml(v.status)}">${escapeHtml(v.status)}</span></td>
      <td class="name-cell dim-cell">VM · ${escapeHtml(v.os_type)}</td>
      <td class="mono-cell ports-cell" title="The stack's containers reach it as ${escapeHtml(v.name)} on these ports">${escapeHtml(ports)}</td>
      <td></td><td></td>
      <td><span class="dim-cell">Start and stop it in VMs</span></td>
    `;
    return tr;
  }

  function groupRow(key, label, count) {
    const tr = document.createElement("tr");
    tr.classList.add("stack-row", "group-row");
    tr.dataset.key = key;
    const open = expanded.has(key);
    tr.innerHTML = `<td colspan="7"><button type="button" class="row-toggle" data-action="toggle" aria-expanded="${open}">▾</button>${escapeHtml(label)} <span class="dim-cell">${count}</span></td>`;
    tr.querySelector(".row-toggle").addEventListener("click", () => toggleKey(key));
    return tr;
  }

  function toggleKey(key) {
    if (expanded.has(key)) expanded.delete(key);
    else expanded.add(key);
    renderRows(lastStacks);
  }

  function appendStack(stack) {
    bodyEl.appendChild(stackRow(stack));
    if (expanded.has(`stack:${stack.name}`)) {
      for (const c of stack.containers) bodyEl.appendChild(containerRow(stack, c));
      for (const v of stackVMs(stack)) bodyEl.appendChild(vmMemberRow(stack, v));
    }
  }

  const drawRows = steadyRows(bodyEl, () => fillRows(lastStacks));

  function renderRows(stacks) {
    lastStacks = stacks;
    drawRows();
  }

  function fillRows(stacks) {
    const key = SORT_KEYS[sortColumn];
    const sorted = [...stacks].sort((a, b) => {
      const va = key(a);
      const vb = key(b);
      if (va < vb) return sortAsc ? -1 : 1;
      if (va > vb) return sortAsc ? 1 : -1;
      return SORT_KEYS.name(a) < SORT_KEYS.name(b) ? -1 : 1;
    });
    const own = sorted.filter((s) => s.ours);
    const other = sorted.filter((s) => !s.ours && !s.helper);
    const helpers = sorted.filter((s) => s.helper);

    statusEl.hidden = own.length + other.length > 0;
    statusEl.textContent = folder.folder ? "No stacks on this host yet: New stack creates one." : "No containers on this host besides GODockerHV's own.";
    tableEl.hidden = stacks.length === 0;
    bodyEl.innerHTML = "";
    own.forEach(appendStack);
    // With a Stacks folder, everything else is folded under one row;
    // without one there is nothing of ours to tell it apart from.
    if (folder.folder && other.length) {
      bodyEl.appendChild(groupRow(OTHER_KEY, "Other containers (not ours)", other.length));
      if (expanded.has(OTHER_KEY)) other.forEach(appendStack);
    } else {
      other.forEach(appendStack);
    }
    helpers.forEach(appendStack);
  }

  loadFolder();
  return { renderRows, loadMissing: () => folderKnown || loadFolder() };
}
