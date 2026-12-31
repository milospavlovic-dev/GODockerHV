// Restore from backup — a host's way to take in a VM from a backup: the
// backups in a folder on that host, by default its backup folder (also
// those of other hosts sharing it), or any folder the user picks. Restores under the VM's name or another one that is free on
// every host; the identity (MAC, IP addresses, UUID) never changes. Runs
// as a background job under the new name, polled while the dialog is open.
import { askConfirm } from "./notice.js";
import { callAPI, callAPIJSON, POLL } from "../api.js";
import { escapeHtml } from "../format.js";
import { poll } from "../host-sections.js";
import { formatBytes, formatTime } from "./backups.js";
import { openBrowseDialog } from "./browse.js";

const dialog = document.getElementById("restore-dialog");
const nodeNameEl = document.getElementById("restore-node-name");
const dirInput = document.getElementById("restore-dir");
const dirBrowseBtn = document.getElementById("restore-dir-browse-btn");
const dirShowBtn = document.getElementById("restore-dir-show-btn");
const folderLineEl = document.getElementById("restore-folder-line");
const errorEl = document.getElementById("restore-error");
const tableEl = document.getElementById("restore-table");
const bodyEl = tableEl.querySelector("tbody");
const formEl = document.getElementById("restore-form");
const pickEl = document.getElementById("restore-pick");
const asInput = document.getElementById("restore-as");
const nameHintEl = document.getElementById("restore-name-hint");
const existingEl = document.getElementById("restore-existing");
const stopLabel = document.getElementById("restore-stop-label");
const stopInput = document.getElementById("restore-stop");
const jobEl = document.getElementById("restore-job");
const goBtn = document.getElementById("restore-go-btn");
const closeBtn = document.getElementById("restore-close-btn");

const POLL_MS = 2000;

let node = null;
let state = null;
let dir = ""; // the folder listed; "" is the host's backup folder
let picked = null;
let jobName = null;
let jobNode = ""; // the host it runs on, whichever one the dialog shows now
let pollTimer = null;
let loads = 0;

function existingNamed(name) {
  return state ? state.existing.filter((e) => e.name === name) : [];
}

function renderList() {
  bodyEl.innerHTML = "";
  tableEl.hidden = state.backups.length === 0;
  for (const b of state.backups) {
    const tr = document.createElement("tr");
    const mine = b.host && b.host === state.host;
    tr.innerHTML = `<td><input type="radio" name="restore-pick"${b.incomplete ? " disabled" : ""}></td>
      <td>${escapeHtml(b.vm)}</td>
      <td>${escapeHtml(b.host || "?")}${mine ? " (this host)" : ""}</td>
      <td>${b.incomplete ? "never finished" : escapeHtml(formatTime(b.created))}</td>
      <td>${escapeHtml(formatBytes(b.size))}</td>
      <td>${b.incomplete ? "" : b.manual ? "manual" : "scheduled"}</td>
      <td>${escapeHtml(b.dir === "." ? "" : b.dir)}</td>
      <td><button type="button">Delete</button></td>`;
    const radio = tr.querySelector("input");
    radio.checked = picked && picked.dir === b.dir && picked.name === b.name;
    radio.addEventListener("change", () => pick(b));
    const deleteBtn = tr.querySelector("button");
    deleteBtn.disabled = running();
    deleteBtn.addEventListener("click", () => deleteBackup(b));
    bodyEl.appendChild(tr);
  }
}

async function deleteBackup(b) {
  const what = `${b.vm}${b.host ? ` from ${b.host}` : ""}, ${b.incomplete ? "never finished" : formatTime(b.created)}`;
  if (!(await askConfirm(`Delete the backup ${b.name} (${what}) for good?`, { title: "Delete backup", ok: "Delete", danger: true }))) return;
  const q = new URLSearchParams({ node: node.name, dir, path: b.dir, backup: b.name });
  try {
    await callAPI(`/api/restore?${q}`, { method: "DELETE" });
  } catch (err) {
    errorEl.textContent = `Failed to delete: ${err.message}`;
    return;
  }
  load();
}

function pick(b) {
  picked = b;
  formEl.hidden = false;
  pickEl.textContent = `${b.vm}${b.host ? ` from ${b.host}` : ""}, ${formatTime(b.created)}`;
  asInput.value = existingNamed(b.vm).length ? `${b.vm.slice(0, 62)}-2` : b.vm;
  renderPick();
}

function renderPick() {
  if (!picked) return;
  const as = asInput.value.trim();
  const taken = as && as !== picked.vm ? existingNamed(as) : [];
  const originals = existingNamed(picked.vm);
  const parts = [];
  if (taken.length) {
    parts.push(`A VM named ${as} already exists on ${taken.map((e) => e.node).join(", ")}: choose another name.`);
  } else if (as === picked.vm && originals.length) {
    parts.push(`${picked.vm} still exists, so this name is taken: choose another one, or delete that VM first (Delete can keep its files).`);
  }
  if (state.unreachable.length) {
    parts.push(`Not checked (no answer): ${state.unreachable.join(", ")}.`);
  }
  nameHintEl.textContent = parts.join(" ");
  existingEl.innerHTML = originals.length
    ? `The original: ${originals
        .map((o) => `<b>${escapeHtml(o.name)}</b> on ${escapeHtml(o.node)} (${escapeHtml(o.status)}${o.autostart ? ", starts with its host" : ""})`)
        .join("; ")}. Both can't run at the same time.`
    : "";
  stopLabel.hidden = originals.length === 0;
  const nameTaken = taken.length > 0 || (as === picked.vm && originals.length > 0);
  goBtn.disabled = !as || nameTaken || state.no_image || running();
}

function running() {
  return jobName !== null;
}

async function load() {
  errorEl.textContent = "";
  folderLineEl.textContent = "Loading…";
  const mine = ++loads;
  let answer;
  try {
    answer = await callAPIJSON(`/api/restore?node=${encodeURIComponent(node.name)}&dir=${encodeURIComponent(dir)}`);
  } catch (err) {
    if (mine !== loads) return;
    folderLineEl.textContent = "";
    errorEl.textContent = `Failed to load: ${err.message}`;
    return;
  }
  if (mine !== loads) return; // another host or folder was asked for meanwhile
  state = answer;
  if (!dirInput.value) dirInput.value = state.folder;
  folderLineEl.textContent = state.folder
    ? state.folder === state.backup_folder
      ? `This host's backup folder: backups of every host that writes to it${state.host ? ` (this host's are under ${state.host}/)` : ""}.`
      : `Backups in ${state.folder} and up to two folders below it.`
    : "";
  const problems = [];
  if (state.error) problems.push(state.error);
  if (state.no_image) problems.push(`${node.name} has no debian13-hypervisor image yet: build it first (Create in the host bar).`);
  if (!state.error && state.backups.length === 0) problems.push(`There are no backups in ${state.folder}.`);
  errorEl.textContent = problems.join(" ");
  if (picked && !state.backups.some((b) => b.dir === picked.dir && b.name === picked.name)) {
    picked = null;
    formEl.hidden = true;
  }
  renderList();
  renderPick();
}

function showDir() {
  dir = dirInput.value.trim();
  picked = null;
  formEl.hidden = true;
  load();
}

async function restore() {
  const as = asInput.value.trim();
  const b = picked;
  const originals = existingNamed(b.vm);
  const where = originals.length ? `\n\n${b.vm} stays on ${originals.map((o) => o.node).join(", ")}${stopInput.checked ? ", shut down, without autostart" : ""}; it is never deleted.` : "";
  if (!(await askConfirm(`Restore ${b.vm} (${formatTime(b.created)}${b.host ? `, from ${b.host}` : ""}) on ${node.name} as ${as}?${where}`, { title: "Restore to host", ok: "Restore" }))) return;
  goBtn.disabled = true;
  const target = node.name;
  try {
    await callAPI("/api/restore", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ node: target, dir: state.folder, path: b.dir, backup: b.name, as, stop_original: originals.length > 0 && stopInput.checked }),
    });
  } catch (err) {
    jobEl.className = "failed";
    jobEl.textContent = `Restore refused: ${err.message}`;
    renderPick();
    return;
  }
  jobName = as;
  jobNode = target;
  jobEl.className = "";
  jobEl.textContent = `Restoring ${as}…`;
  if (node.name === target) renderList(); // Delete waits for the restore
  watchJob();
}

async function watchJob() {
  clearTimeout(pollTimer);
  if (!jobName || !dialog.open) return;
  let job;
  try {
    job = await callAPIJSON(`/api/restore/job?name=${encodeURIComponent(jobName)}&node=${encodeURIComponent(jobNode)}`, POLL);
  } catch (_) {
    pollTimer = setTimeout(watchJob, POLL_MS);
    return;
  }
  if (job && job.running) {
    jobEl.textContent = `Restoring ${jobName}: ${job.step}… (since ${formatTime(job.started)})`;
    pollTimer = setTimeout(watchJob, POLL_MS);
    return;
  }
  if (!job) {
    // GODockerHV was started again meanwhile: it no longer knows.
    jobEl.className = "failed";
    jobEl.textContent = `How the restore of ${jobName} on ${jobNode} ended is not known: GODockerHV was restarted. Look at the VM, and at its folder under Recover.`;
  } else if (job.error) {
    jobEl.className = "failed";
    jobEl.textContent = `Restore of ${jobName} failed: ${job.error}`;
  } else {
    jobEl.className = "";
    const notes = job.notes || [];
    jobEl.innerHTML = `${escapeHtml(jobName)} is restored on ${escapeHtml(jobNode)}, stopped.` +
      (notes.length ? `<ul>${notes.map((n) => `<li>${escapeHtml(n)}</li>`).join("")}</ul>` : "");
  }
  jobName = null;
  poll();
  load();
}

export function openRestoreDialog(n) {
  node = n;
  picked = null;
  formEl.hidden = true;
  jobEl.textContent = "";
  jobEl.className = "";
  nodeNameEl.textContent = n.name;
  dir = "";
  dirInput.value = "";
  state = null;
  bodyEl.innerHTML = "";
  dialog.showModal();
  load();
  if (jobName) watchJob();
}

asInput.addEventListener("input", renderPick);
dirBrowseBtn.addEventListener("click", () => openBrowseDialog(dirInput, node.name));
dirInput.addEventListener("change", showDir);
dirShowBtn.addEventListener("click", showDir);
goBtn.addEventListener("click", restore);
closeBtn.addEventListener("click", () => dialog.close());
dialog.addEventListener("close", () => clearTimeout(pollTimer));
