// Service mode, admin only: who changed what, from where, and whether it
// worked (audit.log next to config.json, newest first).
import { callAPIJSON } from "../api.js";

const auditBtn = document.getElementById("audit-btn");
const auditDialog = document.getElementById("audit-dialog");
const auditFilter = document.getElementById("audit-filter");
const auditFailedOnly = document.getElementById("audit-failed-only");
const auditCount = document.getElementById("audit-count");
const auditBody = document.getElementById("audit-body");
const auditRefreshBtn = document.getElementById("audit-refresh-btn");
const auditCloseBtn = document.getElementById("audit-close-btn");

let entries = [];

function pad(n) {
  return String(n).padStart(2, "0");
}

function localTime(iso) {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function cell(text, cls) {
  const td = document.createElement("td");
  td.textContent = text || "";
  if (cls) td.className = cls;
  return td;
}

function render() {
  const words = auditFilter.value.toLowerCase().split(/\s+/).filter(Boolean);
  const shown = entries.filter((e) => {
    if (auditFailedOnly.checked && e.ok) return false;
    const hay = [e.user, e.ip, e.action, e.target, e.detail, e.node, e.error].join(" ").toLowerCase();
    return words.every((w) => hay.includes(w));
  });
  auditCount.textContent = `${shown.length} of ${entries.length}`;
  auditBody.replaceChildren(
    ...shown.map((e) => {
      const tr = document.createElement("tr");
      tr.append(
        cell(localTime(e.time), "mono-cell"),
        cell(e.user),
        cell(e.ip, "mono-cell"),
        cell(e.action),
        cell(e.target),
        cell(e.detail),
        cell(e.node),
        cell(e.ok ? "OK" : e.error || "failed", e.ok ? "audit-ok" : "audit-failed"),
      );
      return tr;
    }),
  );
}

async function load() {
  try {
    entries = await callAPIJSON("/api/audit");
  } catch (err) {
    entries = [];
    auditCount.textContent = `Failed to read the audit log: ${err.message}`;
    auditBody.replaceChildren();
    return;
  }
  render();
}

auditBtn.addEventListener("click", async () => {
  auditDialog.showModal();
  await load();
  auditFilter.focus();
});
auditFilter.addEventListener("input", render);
auditFailedOnly.addEventListener("change", render);
auditRefreshBtn.addEventListener("click", load);
auditCloseBtn.addEventListener("click", () => auditDialog.close());
