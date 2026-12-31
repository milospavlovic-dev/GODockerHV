// Autostart order — per host: which VMs start with it, in what order, and
// how long to wait after each before the next (internal/autostart).
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml } from "../format.js";
import { poll } from "../host-sections.js";

const dialog = document.getElementById("autostart-dialog");
const hostEl = document.getElementById("autostart-host");
const rowsEl = document.getElementById("autostart-rows");
const statusEl = document.getElementById("autostart-status");
const saveBtn = document.getElementById("autostart-save-btn");
const cancelBtn = document.getElementById("autostart-cancel-btn");
const openBtn = document.getElementById("autostart-btn");

let nodeName = "";
let opened = 0; // counts openings: an answer for an earlier one is dropped
let entries = []; // [{name, delay}] in start order

function render() {
  rowsEl.innerHTML = "";
  if (entries.length === 0) {
    rowsEl.innerHTML = `<tr><td colspan="4">No VM on this host has Autostart.</td></tr>`;
    return;
  }
  entries.forEach((e, i) => {
    const tr = document.createElement("tr");
    tr.innerHTML = `
      <td>${i + 1}</td>
      <td>${escapeHtml(e.name)}</td>
      <td><button type="button" data-move="-1" ${i === 0 ? "disabled" : ""} title="Start earlier">▲</button>
          <button type="button" data-move="1" ${i === entries.length - 1 ? "disabled" : ""} title="Start later">▼</button></td>
      <td><input type="number" min="0" max="3600" step="5" value="${e.delay}" ${i === entries.length - 1 ? "disabled title=\"Last VM: nothing to wait for\"" : ""}> s</td>
    `;
    tr.querySelectorAll("[data-move]").forEach((btn) =>
      btn.addEventListener("click", () => {
        const j = i + Number(btn.dataset.move);
        [entries[i], entries[j]] = [entries[j], entries[i]];
        render();
      }),
    );
    tr.querySelector("input").addEventListener("input", (ev) => {
      e.delay = Math.max(0, Math.min(3600, Math.round(Number(ev.target.value) || 0)));
    });
    rowsEl.appendChild(tr);
  });
}

// openAutostart shows nodeName's autostart VMs, the local machine's by
// default. VMs still on Docker's own restart policy (no order yet) go
// last; saving gives them one.
export async function openAutostart(name) {
  statusEl.textContent = "";
  rowsEl.innerHTML = `<tr><td colspan="4">Loading…</td></tr>`;
  saveBtn.disabled = true;
  const mine = ++opened;
  dialog.showModal();
  try {
    const [nodes, vms] = await Promise.all([callAPIJSON("/api/nodes"), callAPIJSON("/api/vms")]);
    if (mine !== opened) return;
    const node = nodes.find((n) => (name ? n.name === name : !n.ssh_host));
    nodeName = node ? node.name : name || "";
    hostEl.textContent = nodeName;
    entries = vms
      .filter((v) => v.node === nodeName && v.autostart)
      .sort((a, b) => (a.autostart_order || 1e9) - (b.autostart_order || 1e9) || a.name.localeCompare(b.name))
      .map((v) => ({ name: v.name, delay: v.autostart_delay || 0 }));
    saveBtn.disabled = false;
    render();
  } catch (err) {
    if (mine === opened) rowsEl.innerHTML = `<tr><td colspan="4">Failed to load: ${escapeHtml(err.message)}</td></tr>`;
  }
}

saveBtn.addEventListener("click", async () => {
  saveBtn.disabled = true;
  statusEl.textContent = "Saving…";
  try {
    await callAPI("/api/autostart", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        node: nodeName,
        vms: entries.map((e, i) => ({ name: e.name, delay: i === entries.length - 1 ? 0 : e.delay })),
      }),
    });
  } catch (err) {
    statusEl.textContent = `Failed to save: ${err.message}`;
    saveBtn.disabled = false;
    return;
  }
  dialog.close();
  poll();
});

cancelBtn.addEventListener("click", () => dialog.close());
openBtn.addEventListener("click", () => openAutostart());
