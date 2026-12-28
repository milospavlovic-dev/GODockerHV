// Shared addresses: a cluster's or a listener's address that moves between
// "Local IP" VMs of this host by itself. Part of the Networks dialog.
import { callAPI, callAPIJSON } from "../api.js";
import { askConfirm } from "./notice.js";

const listEl = document.getElementById("shared-list");
const ipInput = document.getElementById("shared-ip");
const nameInput = document.getElementById("shared-name");
const vmsEl = document.getElementById("shared-vms");
const saveBtn = document.getElementById("shared-save-btn");
const errorEl = document.getElementById("shared-error");

function button(text, onClick) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = "admin-only";
  b.textContent = text;
  b.addEventListener("click", onClick);
  return b;
}

function url(ip) {
  return `/api/shared-addresses/${encodeURIComponent(ip)}`;
}

function renderList(addresses, vms) {
  const known = new Map(vms.map((v) => [v.name, v]));
  listEl.replaceChildren(...addresses.map((a) => {
    const li = document.createElement("li");
    const span = document.createElement("span");
    const members = a.vms.map((n) => (known.has(n) ? n : `${n} (not on Local IP here)`)).join(", ");
    const routed = a.vms.some((n) => known.get(n)?.running);
    span.textContent = `${a.ip}${a.name ? ` ${a.name}` : ""} (${members})${routed ? "" : ", none running"}`;
    li.append(span, " ", button("Edit", () => fillForm(a)), " ", button("Remove", () => remove(a)));
    return li;
  }));
}

function renderVMs(vms, checked) {
  if (!vms.length) {
    vmsEl.textContent = "No VM on this host is on Local IP.";
    saveBtn.disabled = true;
    return;
  }
  saveBtn.disabled = false;
  vmsEl.replaceChildren(...vms.map((v) => {
    const label = document.createElement("label");
    const box = document.createElement("input");
    box.type = "checkbox";
    box.value = v.name;
    box.checked = checked.has(v.name);
    label.append(box, ` ${v.name} (${v.ip})`);
    return label;
  }));
}

function checkedVMs() {
  return [...vmsEl.querySelectorAll("input:checked")].map((b) => b.value);
}

function fillForm(a) {
  errorEl.textContent = "";
  ipInput.value = a.ip;
  nameInput.value = a.name || "";
  for (const box of vmsEl.querySelectorAll("input")) box.checked = a.vms.includes(box.value);
}

async function reload(checked) {
  const { addresses, vms } = await callAPIJSON("/api/shared-addresses");
  renderList(addresses, vms);
  renderVMs(vms, checked);
}

export async function loadSharedAddresses() {
  errorEl.textContent = "";
  ipInput.value = "";
  nameInput.value = "";
  try {
    await reload(new Set());
  } catch (err) {
    errorEl.textContent = `Failed to load: ${err.message}`;
  }
}

async function remove(a) {
  const ok = await askConfirm(`This machine and the network will no longer reach ${a.ip}. The VMs are not touched.`,
    { title: `Remove ${a.ip}?`, ok: "Remove", danger: true });
  if (!ok) return;
  errorEl.textContent = "";
  try {
    await callAPI(url(a.ip), { method: "DELETE" });
    await reload(new Set(checkedVMs()));
  } catch (err) {
    errorEl.textContent = err.message;
  }
}

saveBtn.addEventListener("click", async () => {
  const ip = ipInput.value.trim();
  const vms = checkedVMs();
  if (!ip || !vms.length) {
    errorEl.textContent = "Type the IP address and tick the VMs that share it.";
    return;
  }
  errorEl.textContent = "";
  saveBtn.disabled = true;
  saveBtn.textContent = "Checking…";
  try {
    await callAPI(url(ip), {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name: nameInput.value.trim(), vms }),
    });
    await loadSharedAddresses();
  } catch (err) {
    errorEl.textContent = err.message;
  } finally {
    saveBtn.disabled = false;
    saveBtn.textContent = "Save address";
  }
});
