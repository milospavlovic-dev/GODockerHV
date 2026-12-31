import { callAPIJSON } from "../api.js";
import { vmURL } from "../format.js";

const LOCAL_IP_NETWORK = "Local IP";

const dialog = document.getElementById("local-ip-dialog");
const vmNameEl = document.getElementById("local-ip-vm-name");
const formEl = document.getElementById("local-ip-form");
const doneEl = document.getElementById("local-ip-done");
const ipInput = document.getElementById("local-ip-ip");
const gwInput = document.getElementById("local-ip-gw");
const errorEl = document.getElementById("local-ip-error");
const guestEl = document.getElementById("local-ip-guest");
const saveBtn = document.getElementById("local-ip-save-btn");
const cancelBtn = document.getElementById("local-ip-cancel-btn");
const copyBtn = document.getElementById("local-ip-copy-btn");
const closeBtn = document.getElementById("local-ip-close-btn");

let current = null;
let saving = false;

export function isLocalIPNetwork(name) {
  return name === LOCAL_IP_NETWORK;
}

function guestInstructions(r) {
  return [
    `Network card with MAC ${r.mac}:`,
    `  IP address  ${r.ip}/${r.prefix}  (netmask ${r.netmask})`,
    `  Gateway     ${r.gateway}`,
    `  DNS         your network's DNS servers`,
    ``,
    `The other card (10.0.2.x) only carries the console, RDP and SSH ports`,
    `from this machine. Give it 10.0.2.15/24 with NO gateway and no DNS,`,
    `so all other traffic leaves through ${r.gateway}.`,
    ``,
    `Host side: ${r.ip} is routed to this VM over ${r.uplink}.`,
  ].join("\n");
}

// Resolves true once the VM was saved on "Local IP", false if cancelled.
export async function openLocalIPDialog(vm) {
  vmNameEl.textContent = vm.name;
  formEl.hidden = false;
  doneEl.hidden = true;
  errorEl.textContent = "";
  ipInput.value = "";
  gwInput.value = "";
  try {
    const cfg = await callAPIJSON(vmURL(vm, "/config"));
    if (cfg.local_ips && cfg.local_ips.length) {
      ipInput.value = cfg.local_ips[0].ip;
      gwInput.value = cfg.local_ips[0].gateway;
    }
  } catch {
    // no saved config: start empty
  }
  dialog.showModal();
  ipInput.focus();
  return new Promise((resolve) => {
    current = { vm, resolve, saved: false };
  });
}

saveBtn.addEventListener("click", async () => {
  if (!current) return;
  const ip = ipInput.value.trim();
  const gateway = gwInput.value.trim();
  if (!ip || !gateway) {
    errorEl.textContent = "Both the IP address and the gateway are required.";
    return;
  }
  errorEl.textContent = "";
  const mine = current;
  saving = true;
  saveBtn.disabled = cancelBtn.disabled = true;
  saveBtn.textContent = "Checking…";
  try {
    const r = await callAPIJSON(vmURL(mine.vm, "/network"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ network: LOCAL_IP_NETWORK, local_ips: [{ ip, gateway }] }),
    });
    mine.saved = true;
    guestEl.textContent = guestInstructions(r);
    formEl.hidden = true;
    doneEl.hidden = false;
  } catch (err) {
    errorEl.textContent = err.message;
  } finally {
    saving = false;
    saveBtn.disabled = cancelBtn.disabled = false;
    saveBtn.textContent = "Save";
  }
});

copyBtn.addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(guestEl.textContent);
    copyBtn.textContent = "Copied!";
  } catch {
    copyBtn.textContent = "Copy failed";
  }
  setTimeout(() => (copyBtn.textContent = "Copy"), 1500);
});

function finish() {
  dialog.close();
}

cancelBtn.addEventListener("click", finish);
closeBtn.addEventListener("click", finish);
// The save can't be called back, and its answer is what to set in the guest.
dialog.addEventListener("cancel", (e) => saving && e.preventDefault());
dialog.addEventListener("close", () => {
  if (current) {
    current.resolve(current.saved);
    current = null;
  }
});
