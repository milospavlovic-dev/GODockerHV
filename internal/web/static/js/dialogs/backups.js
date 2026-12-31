// Backups — whole-VM cold backups (.tar.zst in the host's backup folder),
// Backup now, Restore over the VM, Delete, the host's backup folder and
// schedule, and this VM's part of the schedule (kept in its vm.json).
// Backup and restore run as background jobs on the server; this dialog
// polls their progress while it is open.
import { ask, askConfirm, askText, showAlert } from "./notice.js";
import { callAPI, callAPIJSON, POLL } from "../api.js";
import { vmURL } from "../format.js";
import { openBrowseDialog } from "./browse.js";
import { isAdmin } from "../session.js";

const dialog = document.getElementById("backups-dialog");
const vmNameEl = document.getElementById("backup-vm-name");
const folderLineEl = document.getElementById("backup-folder-line");
const folderInput = document.getElementById("backup-folder-input");
const folderBrowseBtn = document.getElementById("backup-folder-browse-btn");
const folderSaveBtn = document.getElementById("backup-folder-save-btn");
const warningsEl = document.getElementById("backup-folder-warnings");
const jobEl = document.getElementById("backup-job");
const listEl = document.getElementById("backup-list");
const backupNowBtn = document.getElementById("backup-now-btn");
const closeBtn = document.getElementById("backup-close-btn");
const schedLineEl = document.getElementById("backup-sched-line");
const schedHourSelect = document.getElementById("backup-sched-hour");
const schedMinuteSelect = document.getElementById("backup-sched-minute");
const schedDaysEl = document.getElementById("backup-sched-days");
const schedSaveBtn = document.getElementById("backup-sched-save-btn");
const schedOffBtn = document.getElementById("backup-sched-off-btn");
const vmEnabledInput = document.getElementById("backup-vm-enabled");
const vmMayStopInput = document.getElementById("backup-vm-maystop");
const vmKeepInput = document.getElementById("backup-vm-keep");
const vmSaveBtn = document.getElementById("backup-vm-save-btn");
const schedLastEl = document.getElementById("backup-sched-last");

// 24-hour clock in two selects: <input type="time"> shows AM/PM in an
// English browser.
const pad2 = (n) => String(n).padStart(2, "0");
for (let h = 0; h < 24; h++) schedHourSelect.add(new Option(pad2(h), pad2(h)));
for (let m = 0; m < 60; m++) schedMinuteSelect.add(new Option(pad2(m), pad2(m)));
schedHourSelect.value = "02";
schedMinuteSelect.value = "00";

// Monday first; the values are Go's weekdays (0 = Sunday).
const DAYS = [["Mo", 1], ["Tu", 2], ["We", 3], ["Th", 4], ["Fr", 5], ["Sa", 6], ["Su", 0]];
const dayInputs = DAYS.map(([label, value]) => {
  const l = document.createElement("label");
  const input = document.createElement("input");
  input.type = "checkbox";
  input.value = value;
  input.checked = true;
  l.append(input, label);
  schedDaysEl.appendChild(l);
  return input;
});

const POLL_MS = 2000;

let vmName = null;
let vmRef = null; // the VM as the table has it: its name and host
let nodeName = "";
let state = null;
let pollTimer = null;
let folderFilled = false;
let schedFilled = false;
let ready = false;

// Until the VM's own data is there, nothing here may be saved: the fields
// would still hold the VM opened before.
function setReady(on) {
  ready = on;
  for (const el of [folderInput, folderBrowseBtn, folderSaveBtn, schedHourSelect, schedMinuteSelect, ...dayInputs, schedSaveBtn, schedOffBtn, vmEnabledInput, vmMayStopInput, vmKeepInput, vmSaveBtn, backupNowBtn]) {
    el.disabled = !on;
  }
}

export function formatBytes(n) {
  if (!n) return "—";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(i >= 3 ? 1 : 0)} ${units[i]}`;
}

export function formatTime(iso) {
  const d = new Date(iso);
  if (isNaN(d) || d.getFullYear() < 2000) return "";
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function jobRunning() {
  return state && state.job && state.job.running;
}

function renderJob() {
  const job = state.job;
  jobEl.className = "";
  if (!job) {
    jobEl.textContent = "";
  } else if (job.running) {
    jobEl.textContent = `${job.kind === "restore" ? "Restore" : "Backup"} running: ${job.step}… (since ${formatTime(job.started)})`;
  } else if (job.error) {
    jobEl.className = "failed";
    jobEl.textContent = `Last ${job.kind} failed (${formatTime(job.ended)}): ${job.error}`;
  } else {
    jobEl.textContent = `Last ${job.kind} finished OK (${formatTime(job.ended)}).`;
  }
}

function renderList() {
  listEl.innerHTML = "";
  if (!state.folder) {
    listEl.innerHTML = "<li>(no backup folder set for this host yet)</li>";
    return;
  }
  if (state.error) {
    const li = document.createElement("li");
    li.className = "backup-warning";
    li.textContent = state.error;
    listEl.appendChild(li);
    return;
  }
  if (state.backups.length === 0) {
    listEl.innerHTML = "<li>(no backups yet)</li>";
    return;
  }
  for (const b of state.backups) {
    const li = document.createElement("li");
    const when = document.createElement("span");
    when.textContent = b.incomplete ? b.name : formatTime(b.created);
    const meta = document.createElement("span");
    meta.className = "backup-meta";
    meta.textContent = b.incomplete
      ? "unfinished, can't be restored"
      : `${formatBytes(b.size)} (${formatBytes(b.unpacked)} unpacked) · ${b.manual ? "manual" : "scheduled"}`;
    li.append(when, meta);
    if (!b.incomplete) {
      const restoreBtn = document.createElement("button");
      restoreBtn.type = "button";
      restoreBtn.className = "admin-only";
      restoreBtn.textContent = "Restore";
      restoreBtn.disabled = jobRunning();
      restoreBtn.addEventListener("click", () => restoreBackup(b));
      li.appendChild(restoreBtn);
    }
    const deleteBtn = document.createElement("button");
    deleteBtn.type = "button";
    deleteBtn.className = "admin-only";
    deleteBtn.textContent = "Delete";
    deleteBtn.disabled = jobRunning();
    deleteBtn.addEventListener("click", () => deleteBackup(b));
    li.appendChild(deleteBtn);
    listEl.appendChild(li);
  }
}

function describeSchedule(sched) {
  if (!sched) return "";
  const days = sched.days.length === 7 ? "every day" : DAYS.filter(([, v]) => sched.days.includes(v)).map(([l]) => l).join(" ");
  return `${days} at ${sched.time}`;
}

function describeRun(run) {
  const when = formatTime(run.time);
  switch (run.result) {
    case "ok":
      return `Last scheduled backup: ${when}, ${formatBytes(run.size)}, OK${run.message ? ` (${run.message})` : ""}.`;
    case "skipped":
      return `Last scheduled backup skipped (${when}): ${run.message}.`;
    case "missed":
      return `Last scheduled backup missed (${when}): ${run.message}.`;
    default:
      return `Last scheduled backup failed (${when}): ${run.message}`;
  }
}

function renderSched() {
  const sc = state.sched;
  let line = sc.schedule
    ? `Host schedule: ${describeSchedule(sc.schedule)} (the host's clock).`
    : `No backup schedule on ${state.node}.`;
  if (sc.schedule && sc.helper !== "running") line += " The backup helper is not running on this host!";
  else if (sc.schedule && sc.next && formatTime(sc.next)) line += ` Next: ${formatTime(sc.next)}.`;
  if (sc.current === vmName) line += " A scheduled backup of this VM is running now.";
  schedLineEl.textContent = line;
  if (!schedFilled) {
    if (sc.schedule) {
      [schedHourSelect.value, schedMinuteSelect.value] = sc.schedule.time.split(":");
      for (const input of dayInputs) input.checked = sc.schedule.days.includes(Number(input.value));
    }
    if (sc.settings) {
      vmEnabledInput.checked = sc.settings.enabled;
      vmMayStopInput.checked = sc.settings.may_stop;
      vmKeepInput.value = sc.settings.keep;
      schedFilled = true;
    }
  }
  schedOffBtn.disabled = !sc.schedule;
  schedSaveBtn.disabled = !state.folder;
  for (const input of [vmEnabledInput, vmMayStopInput, vmKeepInput]) input.disabled = !isAdmin();
  const last = sc.last;
  schedLastEl.className = last && last.result !== "ok" ? "failed" : "";
  let text = last ? describeRun(last) : "";
  if (last && last.result !== "ok" && last.last_ok && formatTime(last.last_ok)) text += ` Last good one: ${formatTime(last.last_ok)}.`;
  schedLastEl.textContent = text;
}

function render() {
  if (!ready) setReady(true);
  nodeName = state.node;
  folderLineEl.textContent = state.folder
    ? `Backup folder on ${state.host || state.node}: ${state.folder}`
    : `No backup folder is set for ${state.node}.${isAdmin() ? " Pick one below (another disk, or an NFS/SMB share the host mounts)." : " An admin has to set one."}`;
  // Polls leave a folder being typed alone; showModal() focuses this field,
  // so the first render after opening must fill it anyway.
  if (!folderFilled || document.activeElement !== folderInput) folderInput.value = state.folder || "";
  folderFilled = true;
  warningsEl.textContent = (state.warnings || []).join(" ");
  backupNowBtn.disabled = !isAdmin() || !state.folder || jobRunning();
  backupNowBtn.title = !isAdmin() ? "Only an admin can make a backup" : !state.folder ? "Set a backup folder first" : jobRunning() ? "Wait for the running job" : "";
  renderJob();
  renderSched();
  renderList();
}

async function reload(poll = false) {
  const vm = vmRef;
  let answer;
  try {
    answer = await callAPIJSON(vmURL(vmRef, "/backups"), poll ? POLL : undefined);
  } catch (err) {
    if (vm === vmRef) folderLineEl.textContent = `Failed to load backups: ${err.message}`;
    return;
  }
  if (vm !== vmRef) return; // opened for another VM meanwhile
  state = answer;
  render();
  clearTimeout(pollTimer);
  if (jobRunning() && dialog.open) {
    pollTimer = setTimeout(() => reload(true), POLL_MS);
  }
}

async function startJob(path, body) {
  try {
    await callAPI(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  } catch (err) {
    showAlert(err.message);
  }
  reload();
}

async function backupNow() {
  await reload();
  let stop = false;
  if (state && state.status === "running") {
    if (!(await askConfirm(`${vmName} is running. Shut it down for the backup and start it again afterwards?`, { title: "Back up now", ok: "Shut down and back up" }))) return;
    stop = true;
  }
  startJob(vmURL(vmRef, "/backups"), { stop });
}

async function restoreBackup(b) {
  const typed = await askText(
    `Everything on ${vmName} since ${formatTime(b.created)} is lost. The VM must be stopped.\n\nType the VM name to confirm:`,
    { title: `Restore ${vmName} to this backup?`, ok: "Restore", danger: true }
  );
  if (typed === null) return;
  if (typed.trim() !== vmName) {
    showAlert("The name does not match; nothing was restored.");
    return;
  }
  // Esc here cancels the restore: it must not quietly mean "without a backup".
  const backupFirst = await ask(
    "Back up the current state first, so this restore can be undone?",
    {
      title: "Restore backup",
      buttons: [
        { label: "Cancel", value: null },
        { label: "Restore without", value: "no" },
        { label: "Back up first (recommended)", value: "yes", primary: true },
      ],
    }
  );
  if (backupFirst === null) return;
  startJob(vmURL(vmRef, `/backups/${encodeURIComponent(b.name)}/restore`), { backup_first: backupFirst === "yes" });
}

async function deleteBackup(b) {
  if (!(await askConfirm(`Delete the backup ${b.name} for good?`, { title: "Delete backup", ok: "Delete", danger: true }))) return;
  try {
    await callAPI(vmURL(vmRef, `/backups/${encodeURIComponent(b.name)}`), { method: "DELETE" });
  } catch (err) {
    showAlert(`Failed to delete: ${err.message}`);
  }
  reload();
}

async function saveFolder() {
  const folder = folderInput.value.trim();
  if (!folder) return;
  folderSaveBtn.disabled = true;
  warningsEl.textContent = "Checking that the folder can be written and read…";
  try {
    await callAPIJSON("/api/backup-folder", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ node: nodeName, folder }),
    });
    folderFilled = false;
  } catch (err) {
    warningsEl.textContent = "";
    showAlert(err.message);
  } finally {
    folderSaveBtn.disabled = false;
  }
  reload();
}

async function postJSON(path, body) {
  await callAPI(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

async function saveSchedule(off) {
  const days = dayInputs.filter((i) => i.checked).map((i) => Number(i.value));
  if (!off && days.length === 0) {
    showAlert("Pick at least one day.");
    return;
  }
  schedSaveBtn.disabled = schedOffBtn.disabled = true;
  try {
    await postJSON("/api/backup-schedule", off ? { node: nodeName, off: true } : { node: nodeName, time: `${schedHourSelect.value}:${schedMinuteSelect.value}`, days });
  } catch (err) {
    showAlert(err.message);
  }
  reload();
}

async function saveVMSettings() {
  const keep = Number(vmKeepInput.value);
  if (!Number.isInteger(keep) || keep < 1 || keep > 365) {
    showAlert("Keep 1 to 365 scheduled backups.");
    return;
  }
  vmSaveBtn.disabled = true;
  try {
    await postJSON(vmURL(vmRef, "/backup-settings"), {
      enabled: vmEnabledInput.checked,
      may_stop: vmMayStopInput.checked,
      keep,
    });
    schedFilled = false;
  } catch (err) {
    showAlert(err.message);
  } finally {
    vmSaveBtn.disabled = false;
  }
  reload();
}

export function openBackupsDialog(vm) {
  const name = vm.name;
  vmRef = vm;
  vmName = name;
  nodeName = vm.node;
  state = null;
  folderFilled = false;
  schedFilled = false;
  schedLineEl.textContent = "";
  schedLastEl.textContent = "";
  vmNameEl.textContent = name;
  folderLineEl.textContent = "Loading…";
  warningsEl.textContent = "";
  jobEl.textContent = "";
  listEl.innerHTML = "";
  folderInput.value = "";
  schedHourSelect.value = "02";
  schedMinuteSelect.value = "00";
  for (const input of dayInputs) input.checked = true;
  vmEnabledInput.checked = vmMayStopInput.checked = false;
  vmKeepInput.value = 7;
  setReady(false);
  dialog.showModal();
  reload();
}

folderBrowseBtn.addEventListener("click", () => openBrowseDialog(folderInput, nodeName));
folderSaveBtn.addEventListener("click", saveFolder);
backupNowBtn.addEventListener("click", backupNow);
closeBtn.addEventListener("click", () => dialog.close());
schedSaveBtn.addEventListener("click", () => saveSchedule(false));
schedOffBtn.addEventListener("click", () => {
  askConfirm(`Turn off scheduled backups on ${nodeName}? Existing backups stay.`, { title: "Scheduled backups", ok: "Turn off" }).then((yes) => yes && saveSchedule(true));
});
vmSaveBtn.addEventListener("click", saveVMSettings);
dialog.addEventListener("close", () => clearTimeout(pollTimer));
