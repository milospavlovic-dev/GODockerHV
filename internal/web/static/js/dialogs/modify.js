// Modify — edit an existing VM's cores/threads/RAM/extra disks. Backed by
// handleModifyVM, which removes and recreates the container from the
// merged vm.json (same "if not exists" disk semantics as the recover flow),
// so the boot disk is never touched and a newly added extra disk is only
// created the next time the VM actually starts.
import { showAlert } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml, normalizeDiskSize, renderRemovableList, vmURL } from "../format.js";
import { poll } from "../host-sections.js";

const modifyDialog = document.getElementById("modify-dialog");
const modifyForm = document.getElementById("modify-form");
const modifyVmNameEl = document.getElementById("modify-vm-name");
const modifyErrorEl = document.getElementById("modify-error");
const modifyIsoListEl = document.getElementById("modify-iso-list");
const modifyIsoPickerEl = document.getElementById("modify-iso-picker");
const modifyExtraDiskListEl = document.getElementById("modify-extra-disk-list");
const modifyExtraDiskSizeInput = document.getElementById("modify-extra-disk-size");
const modifySaveBtn = document.getElementById("modify-save-btn");
const modifyCancelBtn = document.getElementById("modify-cancel-btn");
const modifyOsLabelEl = document.getElementById("modify-os-label");
const modifyOsHintEl = document.getElementById("modify-os-hint");

let modifyVm = null;
let modifyIsoFiles = [];
let modifyExtraDisks = []; // {size, index}: index is the N of the disk's dataN file, 0 for a new disk

function renderModifyIsoList() {
  renderRemovableList(modifyIsoListEl, modifyIsoFiles, renderModifyIsoList);
}

document.getElementById("modify-add-iso-btn").addEventListener("click", () => {
  if (modifyIsoPickerEl.value) {
    modifyIsoFiles.push(modifyIsoPickerEl.value);
    renderModifyIsoList();
  }
});

function renderModifyExtraDiskList() {
  renderRemovableList(modifyExtraDiskListEl, modifyExtraDisks, renderModifyExtraDiskList, (d) => (d.index ? `data${d.index}: ${d.size}` : `new: ${d.size}`));
}

document.getElementById("modify-add-extra-disk-btn").addEventListener("click", () => {
  const size = modifyExtraDiskSizeInput.value.trim();
  if (size) {
    modifyExtraDisks.push({ size: normalizeDiskSize(size), index: 0 });
    modifyExtraDiskSizeInput.value = "";
    renderModifyExtraDiskList();
  }
});

export async function openModifyDialog(vm) {
  const name = vm.name;
  modifyVm = vm;
  modifyVmNameEl.textContent = name;
  modifyErrorEl.hidden = true;
  try {
    const cfg = await callAPIJSON(vmURL(vm, "/config"));
    if (modifyVm !== vm) return;
    modifyForm.cores.value = cfg.cores;
    modifyForm.threads.value = cfg.threads;
    modifyForm.ram_gb.value = cfg.ram_gb;
    // Linux and Windows share a disk layout and differ only in the
    // template, so a VM created with the wrong one can be switched.
    const switchable = cfg.os_type === "Linux" || cfg.os_type === "Windows";
    modifyOsLabelEl.hidden = modifyOsHintEl.hidden = !switchable;
    if (switchable) modifyForm.os_type.value = cfg.os_type;
    const index = cfg.extra_disk_index || [];
    modifyExtraDisks = (cfg.extra_disk_sizes || []).map((size, i) => ({ size, index: index[i] || i + 1 }));
    renderModifyExtraDiskList();

    let isoFilesAvailable = [];
    try {
      isoFilesAvailable = await callAPIJSON(`/api/isos?node=${encodeURIComponent(vm.node)}`);
    } catch (err) {
      modifyErrorEl.textContent = `No ISO files to pick from: ${err.message}`;
      modifyErrorEl.hidden = false;
    }
    if (modifyVm !== vm) return; // opened for another VM meanwhile
    modifyIsoPickerEl.innerHTML =
      `<option value="">-- select an ISO --</option>` +
      isoFilesAvailable.map((f) => `<option value="${escapeHtml(f)}">${escapeHtml(f)}</option>`).join("");
    modifyIsoFiles = [...(cfg.iso_files || [])];
    renderModifyIsoList();
  } catch (err) {
    showAlert(`Failed to load current config for ${name}: ${err.message}`);
    return;
  }
  modifyDialog.showModal();
}

modifySaveBtn.addEventListener("click", async () => {
  if (!modifyForm.reportValidity()) return;
  try {
    await callAPI(vmURL(modifyVm, "/modify"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        cores: Number(modifyForm.cores.value),
        threads: Number(modifyForm.threads.value),
        ram_gb: Number(modifyForm.ram_gb.value),
        extra_disk_sizes: modifyExtraDisks.map((d) => d.size),
        extra_disk_index: modifyExtraDisks.map((d) => d.index),
        iso_files: modifyIsoFiles,
        os_type: modifyOsLabelEl.hidden ? undefined : modifyForm.os_type.value,
      }),
    });
    modifyDialog.close();
    poll();
  } catch (err) {
    modifyErrorEl.textContent = `Failed to modify ${modifyVm.name}: ${err.message}`;
    modifyErrorEl.hidden = false;
  }
});

modifyCancelBtn.addEventListener("click", () => modifyDialog.close());
