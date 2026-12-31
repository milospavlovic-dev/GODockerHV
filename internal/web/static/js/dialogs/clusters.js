// Kubernetes clusters: the list (nodes, VM and Kubernetes state, progress of
// a step), Start/Stop, start with host, "New cluster", Add/Remove node,
// Upgrade k3s, kubeconfig, delete. Clusters made by the GODockerHV of a
// remote host are listed too ("made on"); only that app changes their
// nodes, upgrades or deletes them.
import { callAPI, callAPIJSON, callAPIText, POLL } from "../api.js";
import { escapeHtml } from "../format.js";
import { askConfirm } from "./notice.js";
import { poll } from "../host-sections.js";

const LOCAL_NODE = "This machine";

const clustersBtn = document.getElementById("clusters-btn");
const clustersDialog = document.getElementById("clusters-dialog");
const clustersList = document.getElementById("clusters-list");
const clustersNewBtn = document.getElementById("clusters-new-btn");
const clustersCloseBtn = document.getElementById("clusters-close-btn");

const newDialog = document.getElementById("cluster-new-dialog");
const newForm = document.getElementById("cluster-new-form");
const newError = document.getElementById("cluster-new-error");
const newImage = document.getElementById("cluster-new-image");
const newVersion = document.getElementById("cluster-new-version");
const newMode = document.getElementById("cluster-new-mode");
const newLipCommon = document.getElementById("cluster-new-lip-common");
const newNodes = document.getElementById("cluster-new-nodes");
const newAddAgent = document.getElementById("cluster-new-add-agent");
const newCancel = document.getElementById("cluster-new-cancel");
const newCreate = document.getElementById("cluster-new-create");

const addDialog = document.getElementById("cluster-add-dialog");
const addForm = document.getElementById("cluster-add-form");
const addName = document.getElementById("cluster-add-name");
const addError = document.getElementById("cluster-add-error");
const addHost = document.getElementById("cluster-add-host");
const addOneHost = document.getElementById("cluster-add-onehost");
const addLip = document.getElementById("cluster-add-lip");
const addCancel = document.getElementById("cluster-add-cancel");
const addOk = document.getElementById("cluster-add-ok");

const upDialog = document.getElementById("cluster-upgrade-dialog");
const upForm = document.getElementById("cluster-upgrade-form");
const upName = document.getElementById("cluster-upgrade-name");
const upError = document.getElementById("cluster-upgrade-error");
const upCurrent = document.getElementById("cluster-upgrade-current");
const upVersion = document.getElementById("cluster-upgrade-version");
const upSnap = document.getElementById("cluster-upgrade-snap");
const upCancel = document.getElementById("cluster-upgrade-cancel");
const upOk = document.getElementById("cluster-upgrade-ok");

// Outside clustersList, which every refresh fills anew.
const listError = document.createElement("p");
listError.className = "error";
listError.hidden = true;
clustersList.before(listError);

let refreshTimer = null;
let lastList = [];
let addCluster = null;
let hosts = [];
let nodes = [];
// Kubernetes' own view per cluster (key: owner/name), read from its server
// node while the dialog is open.
const k8sStates = new Map();

function clusterKey(c) {
  return c.owner ? `${c.owner}/${c.name}` : c.name;
}

function ownerQuery(owner) {
  return owner ? `?owner=${encodeURIComponent(owner)}` : "";
}

function stateLabel(n) {
  return n.status === "running" ? "Running" : n.status === "exited" || n.status === "created" ? "Stopped" : n.status;
}

function k8sLabel(st, n) {
  if (n.status !== "running") return "";
  if (!st) return "…";
  if (st.error) return "?";
  return st.nodes[n.vm] || "not joined";
}

function podsText(st) {
  if (!st || st.error) return "";
  const other = Object.entries(st.pods_other || {}).map(([phase, count]) => `${count} ${phase.toLowerCase()}`);
  return [`${st.pods_running} running`, ...other].join(", ");
}

function renderClusters(list) {
  if (!list.length) {
    clustersList.innerHTML = `<p class="hint">No clusters yet. A cluster is a few VMs working as one: Kubernetes spreads your containers over them and restarts them elsewhere when a node goes down.</p>`;
    return;
  }
  // What the user has open or scrolled stays that way.
  const logs = new Map([...clustersList.querySelectorAll("details[open]")].map((d) => {
    const pre = d.querySelector("pre");
    const atEnd = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 20;
    return [d.closest(".cluster-card").dataset.key, atEnd ? Infinity : pre.scrollTop];
  }));
  clustersList.innerHTML = list.map((c) => {
    const key = clusterKey(c);
    const st = k8sStates.get(key);
    const job = c.job;
    const busy = job && job.running;
    const failed = job && !job.running && job.error;
    const running = c.nodes.filter((n) => n.status === "running").length;
    const reachable = c.nodes.every((n) => n.status !== "not reachable from here");
    const ownTitle = c.owner ? `Only the GODockerHV of ${c.owner} can change this cluster: open it there` : "";
    const changeOff = c.owner || busy || !c.has_kubeconfig;
    const changeTitle = (what) => ownTitle || (busy ? "Wait for the current step" : !c.has_kubeconfig ? "The cluster is not finished" : what);
    const removeBtn = (n) => n.role === "server" ? "" :
      `<button type="button" data-act="remove" data-vm="${escapeHtml(n.vm)}" class="admin-only" ${changeOff ? "disabled" : ""} title="${escapeHtml(changeTitle("Kubernetes moves this node's pods to the other nodes (drain), then the VM is deleted with its disk"))}">Remove</button>`;
    const rows = c.nodes.map((n) => `<tr>
        <td>${escapeHtml(n.vm)}</td><td>${escapeHtml(n.role)}</td><td>${escapeHtml(n.host)}</td>
        <td>${escapeHtml(n.address)}</td><td>${escapeHtml(stateLabel(n))}</td>
        <td title="How Kubernetes sees this node">${escapeHtml(k8sLabel(st, n))}</td><td>${removeBtn(n)}</td></tr>`).join("");
    const step = busy
      ? `<p class="cluster-step">⏳ ${escapeHtml(job.step)}</p>`
      : failed ? `<p class="cluster-step error">${escapeHtml(job.error)}</p>` : "";
    const log = job && job.log && job.log.length
      ? `<details${logs.has(key) ? " open" : ""}><summary>Progress</summary><pre>${escapeHtml(job.log.join("\n"))}</pre></details>` : "";
    const kubeTitle = c.has_kubeconfig
      ? "The file kubectl, Lens or Headlamp use to reach this cluster. It gives full control of the cluster: keep it private."
      : "Ready once all nodes have joined";
    const pods = podsText(st);
    const facts = [
      st && !st.error && st.version && st.version !== c.version ? `<span title="The nodes report another k3s version than the cluster was made with">running k3s ${escapeHtml(st.version)}</span>` : "",
      pods ? `<span title="Your pods (copies of your apps), without k3s's own in kube-system">pods: ${escapeHtml(pods)}</span>` : "",
      st && st.error ? `<span class="error" title="${escapeHtml(st.error)}">Kubernetes did not answer</span>` : "",
    ].filter(Boolean).join(" · ");
    const autostart = c.nodes.length > 0 && c.nodes.every((n) => n.autostart);
    const unreachTitle = "A node is on a host this app does not know";
    const startTitle = !reachable ? unreachTitle : busy ? "Wait for the current step" : running === c.nodes.length ? "All nodes run" : "Starts the server, waits for Kubernetes, then the agents";
    const stopTitle = !reachable ? unreachTitle : busy ? "Wait for the current step" : running === 0 ? "No node runs" : "Stops the agents, then the server (guests shut down cleanly)";
    const madeOn = c.owner ? ` <span class="cluster-owner" title="This cluster was made by the GODockerHV on ${escapeHtml(c.owner)}; delete it there">made on ${escapeHtml(c.owner)}</span>` : "";
    const del = c.owner ? "" : `<button type="button" data-act="delete" class="admin-only" ${busy ? "disabled title=\"Wait for the current step\"" : ""}>Delete cluster</button>`;
    return `<div class="cluster-card" data-key="${escapeHtml(key)}" data-name="${escapeHtml(c.name)}" data-owner="${escapeHtml(c.owner || "")}">
      <h3>${escapeHtml(c.name)}${madeOn} <span class="cluster-meta">${escapeHtml(c.image)} · k3s ${escapeHtml(c.version)} · ${escapeHtml(c.network)} · user ${escapeHtml(c.user)}</span></h3>
      ${step}
      ${facts ? `<p class="cluster-facts">${facts}</p>` : ""}
      <table><thead><tr><th>VM</th><th>Role</th><th>Host</th><th>Address</th><th>State</th><th>Kubernetes</th><th></th></tr></thead><tbody>${rows}</tbody></table>
      ${log}
      <div class="cluster-actions">
        <button type="button" data-act="start" class="admin-only" ${!reachable || busy || running === c.nodes.length ? "disabled" : ""} title="${escapeHtml(startTitle)}">Start</button>
        <button type="button" data-act="stop" class="admin-only" ${!reachable || busy || running === 0 ? "disabled" : ""} title="${escapeHtml(stopTitle)}">Stop</button>
        <label class="admin-only" title="${escapeHtml(reachable ? "Start the cluster when its hosts start: the server first, the agents 60 s later. It shows in each host's Autostart list." : unreachTitle)}"><input type="checkbox" data-act="autostart" ${autostart ? "checked" : ""} ${!reachable || busy ? "disabled" : ""}> Start with host</label>
 <button type="button" data-act="add" class="admin-only" ${changeOff ? "disabled" : ""} title="${escapeHtml(changeTitle("One more agent: a VM that runs your pods"))}">Add node…</button>
        <button type="button" data-act="upgrade" class="admin-only" ${changeOff ? "disabled" : ""} title="${escapeHtml(changeTitle("Move the cluster to a newer k3s (Kubernetes) version, with a snapshot to go back to"))}">Upgrade k3s…</button>
        <button type="button" data-act="kubeconfig" class="admin-only" ${c.has_kubeconfig ? "" : "disabled"} title="${escapeHtml(kubeTitle)}">Download kubeconfig</button>
        ${del}
      </div>
    </div>`;
  }).join("");
  for (const card of clustersList.querySelectorAll(".cluster-card")) {
    const pre = card.querySelector("details[open] pre");
    if (pre) pre.scrollTop = Math.min(logs.get(card.dataset.key), pre.scrollHeight);
  }
}

async function loadStates(list, options) {
  await Promise.all(list.map(async (c) => {
    const server = c.nodes.find((n) => n.role === "server");
    const key = clusterKey(c);
    if (!server || server.status !== "running" || (c.job && c.job.running)) {
      k8sStates.delete(key);
      return;
    }
    try {
      k8sStates.set(key, await callAPIJSON(`/api/clusters/${encodeURIComponent(c.name)}/state${ownerQuery(c.owner)}`, options));
    } catch (err) {
      k8sStates.set(key, { error: err.message });
    }
  }));
}

let refreshes = 0;

async function refresh(options) {
  clearTimeout(refreshTimer);
  const mine = ++refreshes;
  let wait = 10000;
  try {
    const list = await callAPIJSON("/api/clusters", options);
    if (mine !== refreshes) return;
    if (listError.dataset.from === "refresh") showListError("");
    lastList = list;
    renderClusters(list);
    await loadStates(list, options);
    if (mine !== refreshes) return;
    renderClusters(list);
    if (list.some((c) => c.job && c.job.running)) wait = 3000;
  } catch (err) {
    if (mine !== refreshes) return;
    showListError(err.message, "refresh");
  }
  if (clustersDialog.open) refreshTimer = setTimeout(() => refresh(POLL), wait);
}

// An action's error stays until the next action, a failed refresh's until
// one works.
function showListError(msg, from = "action") {
  if (from === "refresh" && !listError.hidden && listError.dataset.from === "action") return;
  listError.textContent = msg;
  listError.hidden = !msg;
  listError.dataset.from = from;
}

clustersList.addEventListener("change", async (e) => {
  const box = e.target.closest("input[data-act=autostart]");
  if (!box) return;
  const card = box.closest(".cluster-card");
  showListError("");
  box.disabled = true;
  try {
    await callAPI(`/api/clusters/${encodeURIComponent(card.dataset.name)}/autostart${ownerQuery(card.dataset.owner)}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ enabled: box.checked }),
    });
  } catch (err) {
    showListError(err.message);
  }
  await refresh();
  poll();
});

clustersList.addEventListener("click", async (e) => {
  const btn = e.target.closest("button[data-act]");
  if (!btn) return;
  const card = btn.closest(".cluster-card");
  showListError("");
  const name = card.dataset.name;
  const q = ownerQuery(card.dataset.owner);
  if (btn.dataset.act === "kubeconfig") {
    try {
      const text = await callAPIText(`/api/clusters/${encodeURIComponent(name)}/kubeconfig${q}`);
      const a = document.createElement("a");
      a.href = URL.createObjectURL(new Blob([text], { type: "application/yaml" }));
      a.download = `${name}.kubeconfig.yaml`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    } catch (err) {
      showListError(err.message);
    }
    return;
  }
  if (btn.dataset.act === "start" || btn.dataset.act === "stop") {
    if (btn.dataset.act === "stop") {
      const ok = await askConfirm(
        `Stop cluster ${name}? Every node shuts down, and the apps running in the cluster stop until you start it again.`,
        { title: "Stop cluster", ok: "Stop" });
      if (!ok) return;
    }
    btn.disabled = true;
    try {
      await callAPI(`/api/clusters/${encodeURIComponent(name)}/${btn.dataset.act}${q}`, { method: "POST" });
    } catch (err) {
      showListError(err.message);
    }
    k8sStates.delete(card.dataset.key);
    await refresh();
    poll();
    return;
  }
  if (btn.dataset.act === "add") {
    openAddNode(lastList.find((c) => !c.owner && c.name === name));
    return;
  }
  if (btn.dataset.act === "upgrade") {
    openUpgrade(name);
    return;
  }
  if (btn.dataset.act === "remove") {
    const vmName = btn.dataset.vm;
    const ok = await askConfirm(
      `Remove ${vmName} from cluster ${name}? Kubernetes first moves its pods to the other nodes (drain), then the VM is deleted with its disk.`,
      { title: "Remove node", ok: "Remove", danger: true });
    if (!ok) return;
    btn.disabled = true;
    try {
      await callAPI(`/api/clusters/${encodeURIComponent(name)}/nodes/${encodeURIComponent(vmName)}`, { method: "DELETE" });
    } catch (err) {
      showListError(err.message);
    }
    await refresh();
    poll();
    return;
  }
  if (btn.dataset.act === "delete") {
    const ok = await askConfirm(
      `Delete cluster ${name}? Its node VMs are removed with their disks, and everything running in the cluster is gone.`,
      { title: "Delete cluster", ok: "Delete", danger: true });
    if (!ok) return;
    btn.disabled = true;
    try {
      await callAPI(`/api/clusters/${encodeURIComponent(name)}`, { method: "DELETE" });
    } catch (err) {
      showListError(err.message);
    }
    await refresh();
    poll();
  }
});

clustersBtn.addEventListener("click", async () => {
  clustersList.innerHTML = `<p class="hint">Loading…</p>`;
  showListError("");
  k8sStates.clear();
  clustersDialog.showModal();
  await refresh();
});
clustersCloseBtn.addEventListener("click", () => {
  clearTimeout(refreshTimer);
  clustersDialog.close();
});

// --- New cluster ---

function showNewError(msg) {
  newError.textContent = msg;
  newError.hidden = !msg;
}

function nodeRow(n, i) {
  const opts = hosts.map((h) => `<option value="${escapeHtml(h)}" ${h === n.host ? "selected" : ""}>${escapeHtml(h)}</option>`).join("");
  const label = i === 0 ? "server" : `agent ${i}`;
  return `<tr data-i="${i}">
    <td>${label}</td>
    <td><select data-f="host">${opts}</select></td>
    <td><input type="number" data-f="cores" min="1" max="32" value="${n.cores}"></td>
    <td><input type="number" data-f="ram_gb" min="1" max="256" value="${n.ram_gb}"></td>
    <td><input type="number" data-f="disk_gb" min="4" value="${n.disk_gb}"></td>
    <td class="lip-col"><input data-f="ip" value="${escapeHtml(n.ip || "")}" placeholder="192.168.1.${71 + i}"></td>
    <td>${i === 0 ? "" : `<button type="button" data-remove="${i}" title="Remove this agent">✕</button>`}</td>
  </tr>`;
}

function readRows() {
  for (const tr of newNodes.querySelectorAll("tr[data-i]")) {
    const n = nodes[Number(tr.dataset.i)];
    for (const el of tr.querySelectorAll("[data-f]")) {
      n[el.dataset.f] = el.type === "number" ? Number(el.value) : el.value.trim();
    }
  }
}

function renderRows() {
  newNodes.innerHTML = nodes.map(nodeRow).join("");
}

function renderMode() {
  const lip = newMode.value === "lip";
  newForm.classList.toggle("lip", lip);
  newLipCommon.hidden = !lip;
  if (!lip) {
    readRows();
    for (const n of nodes) n.host = nodes[0].host;
    renderRows();
  }
  for (const sel of newNodes.querySelectorAll("select[data-f=host]")) {
    sel.disabled = !lip && sel.closest("tr").dataset.i !== "0";
  }
}

newNodes.addEventListener("change", (e) => {
  if (e.target.dataset.f === "host" && newMode.value === "one") {
    readRows();
    for (const n of nodes) n.host = e.target.value;
    renderRows();
    renderMode();
  }
  if (e.target.dataset.f === "host") loadNewImages();
});
newNodes.addEventListener("click", (e) => {
  const rm = e.target.closest("button[data-remove]");
  if (!rm) return;
  readRows();
  nodes.splice(Number(rm.dataset.remove), 1);
  renderRows();
  renderMode();
  loadNewImages();
});
newAddAgent.addEventListener("click", () => {
  readRows();
  const last = nodes[nodes.length - 1];
  nodes.push({ host: last.host, cores: 2, ram_gb: 2, disk_gb: 20, ip: "" });
  renderRows();
  renderMode();
});
newMode.addEventListener("change", () => {
  renderMode();
  loadNewImages();
});
newCancel.addEventListener("click", () => newDialog.close());

let imageLoads = 0;

// loadNewImages lists the cloud images, marked where a chosen host lacks one.
async function loadNewImages() {
  readRows();
  const mine = ++imageLoads;
  const chosen = [...new Set(nodes.map((n) => n.host))];
  const lists = await Promise.all(chosen.map((h) =>
    callAPIJSON(`/api/cloud-images?node=${encodeURIComponent(h)}`).catch((err) => ({ error: err.message }))));
  if (mine !== imageLoads) return;
  const failed = lists.find((l) => l.error);
  showNewError(failed ? failed.error : "");
  const keep = newImage.value;
  const all = lists.find((l) => !l.error) || [];
  newImage.innerHTML = all.map((i) => {
    const missing = chosen.filter((h, k) => !lists[k].error && !lists[k].find((x) => x.key === i.key)?.downloaded);
    const note = missing.length ? ` (download it first on ${missing.join(", ")}: New VM → Cloud image)` : "";
    return `<option value="${escapeHtml(i.key)}">${escapeHtml(i.name + note)}</option>`;
  }).join("");
  if (all.some((i) => i.key === keep)) newImage.value = keep;
}

async function loadNewVersions() {
  newVersion.innerHTML = `<option value="">loading…</option>`;
  try {
    const v = await callAPIJSON("/api/k3s-versions");
    newVersion.innerHTML = `<option value="${escapeHtml(v.stable)}">${escapeHtml(v.stable)} (stable)</option>` +
      (v.latest && v.latest !== v.stable ? `<option value="${escapeHtml(v.latest)}">${escapeHtml(v.latest)} (latest)</option>` : "");
  } catch (err) {
    newVersion.innerHTML = `<option value="">not available: ${escapeHtml(err.message)}</option>`;
  }
}

clustersNewBtn.addEventListener("click", async () => {
  newForm.reset();
  showNewError("");
  try {
    hosts = (await callAPIJSON("/api/nodes")).map((n) => n.name);
  } catch (err) {
    showListError(err.message);
    return;
  }
  const first = hosts.includes(LOCAL_NODE) ? LOCAL_NODE : hosts[0];
  nodes = [
    { host: first, cores: 2, ram_gb: 2, disk_gb: 20, ip: "" },
    { host: first, cores: 2, ram_gb: 2, disk_gb: 20, ip: "" },
  ];
  renderRows();
  renderMode();
  newImage.innerHTML = "";
  newDialog.showModal();
  loadNewImages();
  loadNewVersions();
});

newCreate.addEventListener("click", async () => {
  readRows();
  showNewError("");
  const f = newForm;
  const lip = newMode.value === "lip";
  if (!f.name.value.trim()) return showNewError("A name is required.");
  if (!f.version.value) return showNewError("Pick a k3s version.");
  if (!f.ssh_key.value.trim() && !f.password.value) return showNewError("Give your SSH key, a password, or both, so you can log in to the nodes.");
  if (lip && (!f.gateway.value.trim() || nodes.some((n) => !n.ip))) return showNewError("Local IP needs a gateway and an address for every node.");
  const body = {
    name: f.name.value.trim(),
    image: f.image.value,
    version: f.version.value,
    user: f.user.value.trim(),
    ssh_key: f.ssh_key.value.trim(),
    password: f.password.value,
    dns: lip ? f.dns.value.trim() : "",
    nodes: nodes.map((n) => ({
      host: n.host, cores: n.cores, ram_gb: n.ram_gb, disk_gb: n.disk_gb,
      ip: lip ? n.ip : "", gateway: lip ? f.gateway.value.trim() : "",
    })),
  };
  newCreate.disabled = true;
  try {
    await callAPI("/api/clusters", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    newDialog.close();
    await refresh();
    poll();
  } catch (err) {
    showNewError(err.message);
  } finally {
    newCreate.disabled = false;
  }
});

// --- Add node ---

function showAddError(msg) {
  addError.textContent = msg;
  addError.hidden = !msg;
}

function nextAddress(c) {
  const last = c.nodes.map((n) => n.address.split(".").map(Number))
    .filter((p) => p.length === 4)
    .sort((a, b) => a[3] - b[3]).pop();
  return last && last[3] < 254 ? [...last.slice(0, 3), last[3] + 1].join(".") : "";
}

function proposeGateway() {
  if (!addCluster) return;
  const onHost = addCluster.nodes.find((n) => n.host === addHost.value && n.gateway);
  const server = addCluster.nodes.find((n) => n.role === "server");
  addForm.gateway.value = (onHost || server || {}).gateway || "";
}

async function openAddNode(c) {
  if (!c) return;
  addCluster = c;
  addForm.reset();
  showAddError("");
  addName.textContent = c.name;
  const lip = c.network === "Local IP";
  const server = c.nodes.find((n) => n.role === "server");
  addLip.hidden = !lip;
  addOneHost.hidden = lip;
  try {
    const all = lip ? (await callAPIJSON("/api/nodes")).map((n) => n.name) : [server.host];
    addHost.innerHTML = all.map((h) => `<option value="${escapeHtml(h)}" ${h === server.host ? "selected" : ""}>${escapeHtml(h)}</option>`).join("");
  } catch (err) {
    showAddError(err.message);
  }
  if (addCluster !== c) return;
  addHost.disabled = !lip;
  if (lip) {
    addForm.ip.value = nextAddress(c);
    proposeGateway();
  }
  addDialog.showModal();
}

addHost.addEventListener("change", proposeGateway);
addCancel.addEventListener("click", () => addDialog.close());
addOk.addEventListener("click", async () => {
  showAddError("");
  const f = addForm;
  const lip = !addLip.hidden;
  if (lip && (!f.ip.value.trim() || !f.gateway.value.trim())) return showAddError("Give the new node a free address and its gateway.");
  const body = {
    host: addHost.value, cores: Number(f.cores.value), ram_gb: Number(f.ram_gb.value), disk_gb: Number(f.disk_gb.value),
    ip: lip ? f.ip.value.trim() : "", gateway: lip ? f.gateway.value.trim() : "",
  };
  addOk.disabled = true;
  try {
    await callAPI(`/api/clusters/${encodeURIComponent(addCluster.name)}/nodes`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    addDialog.close();
    await refresh();
    poll();
  } catch (err) {
    showAddError(err.message);
  } finally {
    addOk.disabled = false;
  }
});

// --- Upgrade k3s ---

let upCluster = "";

function showUpError(msg) {
  upError.textContent = msg;
  upError.hidden = !msg;
}

async function openUpgrade(name) {
  upCluster = name;
  showUpError("");
  upName.textContent = name;
  upCurrent.textContent = "Asking k3s for newer versions…";
  upVersion.innerHTML = "";
  upOk.disabled = true;
  upForm.classList.remove("nothing");
  upDialog.showModal();
  try {
    const v = await callAPIJSON(`/api/clusters/${encodeURIComponent(name)}/upgrades`);
    if (upCluster !== name) return; // opened for another cluster meanwhile
    upSnap.textContent = "k3s-" + v.current.replace("+", "-");
    if (!v.versions.length) {
      upCurrent.textContent = `The cluster runs k3s ${v.current}, the newest it can move to. Nothing to upgrade.`;
      upForm.classList.add("nothing");
      return;
    }
    upCurrent.textContent = `Now: k3s ${v.current}.`;
    upVersion.innerHTML = v.versions.map((x, i) => `<option value="${escapeHtml(x)}">${escapeHtml(x)}${i === 0 && v.versions.length > 1 ? " (fixes only)" : ""}</option>`).join("");
    upOk.disabled = false;
  } catch (err) {
    if (upCluster !== name) return;
    upCurrent.textContent = "";
    showUpError(err.message);
  }
}

upCancel.addEventListener("click", () => upDialog.close());
upOk.addEventListener("click", async () => {
  showUpError("");
  upOk.disabled = true;
  try {
    await callAPI(`/api/clusters/${encodeURIComponent(upCluster)}/upgrade`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ version: upVersion.value }),
    });
    upDialog.close();
    k8sStates.delete(upCluster);
    await refresh();
    poll();
  } catch (err) {
    showUpError(err.message);
    upOk.disabled = false;
  }
});
