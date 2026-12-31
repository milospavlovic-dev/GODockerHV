// A VM's stacks: which stack networks of its host it is on, and which
// guest ports the stacks reach besides 22 and 3389.
import { callAPIJSON } from "../api.js";
import { escapeHtml, vmURL } from "../format.js";
import { showAlert } from "./notice.js";
import { isLocalIPNetwork } from "./local-ip.js";

const dialog = document.getElementById("vm-stacks-dialog");
const vmNameEl = document.getElementById("vm-stacks-vm-name");
const blockedEl = document.getElementById("vm-stacks-blocked");
const listEl = document.getElementById("vm-stacks-list");
const portsEl = document.getElementById("vm-stacks-ports");
const errorEl = document.getElementById("vm-stacks-error");
const saveBtn = document.getElementById("vm-stacks-save-btn");
const cancelBtn = document.getElementById("vm-stacks-cancel-btn");

let current = null;

function parsePorts(text) {
  const parts = text.split(/[\s,]+/).filter(Boolean);
  const ports = parts.map(Number);
  const bad = parts.find((p, i) => !Number.isInteger(ports[i]) || ports[i] < 1 || ports[i] > 65535);
  if (bad) throw new Error(`"${bad}" is not a port number.`);
  return ports;
}

// stacks: the host's compose stacks as /api/containers lists them.
export async function openVMStacks(vm, stacks, onSaved) {
  const mine = (current = { vm, onSaved });
  vmNameEl.textContent = vm.name;
  errorEl.textContent = "";
  portsEl.value = (vm.stack_ports || []).join(", ");
  const linked = new Map((vm.stack_links || []).map((l) => [l.stack, l.network]));
  const blocked = isLocalIPNetwork(vm.network);
  blockedEl.hidden = !blocked;
  blockedEl.textContent = blocked ? "A VM on Local IP leaves only through its own gateway, so it cannot join a stack. Move it to another network first." : "";
  saveBtn.disabled = true; // until every stack is listed: Save sends the whole list

  const names = [...new Set([...stacks.filter((s) => s.compose && !s.helper).map((s) => s.name), ...linked.keys()])].sort();
  listEl.innerHTML = names.length ? "" : `<li class="hint">No compose stacks on this host.</li>`;
  dialog.showModal();
  for (const name of names) {
    const stack = stacks.find((s) => s.name === name);
    const li = document.createElement("li");
    li.dataset.stack = name;
    li.innerHTML = `<label><input type="checkbox"> <b>${escapeHtml(name)}</b> <span class="hint">${escapeHtml(stack ? stack.state : "not on this host now")}</span></label> <select hidden></select> <span class="hint vm-stacks-note"></span>`;
    listEl.appendChild(li);
    const box = li.querySelector("input");
    const sel = li.querySelector("select");
    const note = li.querySelector(".vm-stacks-note");
    box.checked = linked.has(name);
    box.disabled = blocked;
    let nets = [];
    try {
      nets = await callAPIJSON(`/api/stacks/${encodeURIComponent(name)}/networks?node=${encodeURIComponent(vm.node)}`);
    } catch (err) {
      note.textContent = err.message;
    }
    if (current !== mine) return; // opened for another VM meanwhile
    const saved = linked.get(name);
    if (saved && !nets.includes(saved)) nets.unshift(saved);
    for (const n of nets) sel.add(new Option(n, n));
    if (saved) sel.value = saved;
    else if (nets.includes(`${name}_default`)) sel.value = `${name}_default`;
    sel.hidden = nets.length < 2;
    if (!nets.length) {
      box.disabled = true;
      note.textContent = "Deploy the stack first: it has no network now.";
    } else if (saved && (!stack || stack.state === "down")) {
      note.textContent = "Down: the VM joins again when it is deployed.";
    }
  }
  saveBtn.disabled = blocked;
}

saveBtn.addEventListener("click", async () => {
  errorEl.textContent = "";
  let ports;
  try {
    ports = parsePorts(portsEl.value);
  } catch (err) {
    errorEl.textContent = err.message;
    return;
  }
  const links = [...listEl.querySelectorAll("li[data-stack]")]
    .filter((li) => li.querySelector("input").checked)
    .map((li) => ({ stack: li.dataset.stack, network: li.querySelector("select").value }))
    .filter((l) => l.network);
  saveBtn.disabled = true;
  const mine = current;
  let resp;
  try {
    resp = await callAPIJSON(vmURL(mine.vm, "/stacks"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ links, ports }),
    });
  } catch (err) {
    if (current === mine) errorEl.textContent = err.message;
    else showAlert(`Stacks of ${mine.vm.name}: ${err.message}`);
    return;
  } finally {
    if (current === mine) saveBtn.disabled = false;
  }
  if (current === mine) dialog.close();
  mine.onSaved?.();
  const notes = [...(resp.notes || [])];
  if (resp.missing?.length) notes.unshift(`Not joined now (the stack is down): ${resp.missing.join(", ")}. The VM joins when the stack is deployed.`);
  if (notes.length) showAlert(notes.join("\n\n"));
});

cancelBtn.addEventListener("click", () => dialog.close());
