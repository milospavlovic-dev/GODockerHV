// Read-only view of a VM container's output (start.sh + QEMU): the first
// place to look when a VM won't start. Refreshes while open. The same
// dialog shows a stack's containers, with a picker when there are several.
import { callAPIText, POLL } from "../api.js";
import { vmURL } from "../format.js";

const REFRESH_MS = 3000;

const vmLogDialog = document.getElementById("vm-log-dialog");
const vmLogVmName = document.getElementById("vm-log-vm-name");
const vmLogOutput = document.getElementById("vm-log-output");
const vmLogPicker = document.getElementById("vm-log-picker");
const vmLogNote = document.getElementById("vm-log-note");

const vmLogCopyBtn = document.getElementById("vm-log-copy-btn");
const vmLogCloseBtn = document.getElementById("vm-log-close-btn");

const VM_NOTE = "Last 500 lines, refreshed every 3 s. Modify → Save starts a new log.";
const CONTAINER_NOTE = "Last 500 lines, refreshed every 3 s.";

// The URL of the log being shown; null while closed.
let current = null;
let timer = null;

async function load(options) {
  const url = current;
  let text;
  try {
    text = (await callAPIText(url, options)) || "(empty)";
  } catch (err) {
    text = `Failed to read the log: ${err.message}`;
  }
  if (url !== current) return;
  // Follow the end only if the user hasn't scrolled up to read something.
  const atBottom = vmLogOutput.scrollHeight - vmLogOutput.scrollTop - vmLogOutput.clientHeight < 20;
  if (vmLogOutput.textContent !== text) vmLogOutput.textContent = text;
  if (atBottom) vmLogOutput.scrollTop = vmLogOutput.scrollHeight;
}

export function openVMLog(vm) {
  vmLogPicker.hidden = true;
  vmLogNote.textContent = VM_NOTE;
  show(vm.name, vmURL(vm, "/log"));
}

function containerLogURL(node, name) {
  return `/api/containers/${encodeURIComponent(name)}/log?node=${encodeURIComponent(node)}`;
}

// title names the stack (or the container itself when alone).
export function openContainerLog(node, names, title) {
  vmLogNote.textContent = CONTAINER_NOTE;
  vmLogPicker.hidden = names.length < 2;
  vmLogPicker.innerHTML = "";
  for (const n of names) vmLogPicker.add(new Option(n, n));
  vmLogPicker.onchange = () => show(title, containerLogURL(node, vmLogPicker.value));
  show(title, containerLogURL(node, names[0]));
}

async function show(title, url) {
  current = url;
  vmLogVmName.textContent = title;
  vmLogOutput.textContent = "Loading…";
  if (!vmLogDialog.open) vmLogDialog.showModal();
  vmLogOutput.scrollTop = vmLogOutput.scrollHeight;
  await load();
  if (current !== url) return; // closed, or another log opened
  clearInterval(timer);
  timer = setInterval(() => load(POLL), REFRESH_MS);
}

vmLogDialog.addEventListener("close", () => {
  clearInterval(timer);
  timer = null;
  current = null;
});

vmLogCopyBtn.addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(vmLogOutput.textContent);
    vmLogCopyBtn.textContent = "Copied!";
  } catch {
    vmLogCopyBtn.textContent = "Copy failed";
  }
  setTimeout(() => (vmLogCopyBtn.textContent = "Copy"), 1500);
});

vmLogCloseBtn.addEventListener("click", () => vmLogDialog.close());
