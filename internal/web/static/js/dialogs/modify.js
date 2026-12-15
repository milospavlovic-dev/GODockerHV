// Modify — edit an existing VM's cores/threads/RAM/extra disks. Backed by
// handleModifyVM, which removes and recreates the container from the
// merged vm.json (same "if not exists" disk semantics as the recover flow),
// so the boot disk is never touched and a newly added extra disk is only
// created the next time the VM actually starts.
import { showAlert } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml, normalizeDiskSize, renderRemovableList } from "../format.js";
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

let modifyVmName = null;
let modifyIsoFiles = [];
let modifyExtraDiskSizes = [];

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
  renderRemovableList(modifyExtraDiskListEl, modifyExtraDiskSizes, renderModifyExtraDiskList);
}

document.getElementById("modify-add-extra-disk-btn").addEventListener("click", () => {
  const size = modifyExtraDiskSizeInput.value.trim();
  if (size) {
    modifyExtraDiskSizes.push(normalizeDiskSize(size));
    modifyExtraDiskSizeInput.value = "";
    renderModifyExtraDiskList();
  }
});

export async function openModifyDialog(name) {
  modifyVmName = name;
  modifyVmNameEl.textContent = name;
  modifyErrorEl.hidden = true;
  try {
    const cfg = await callAPIJSON(`/api/vms/${encodeURIComponent(name)}/config`);
    modifyForm.cores.value = cfg.cores;
    modifyForm.threads.value = cfg.threads;
    modifyForm.ram_gb.value = cfg.ram_gb;
    // Linux and Windows share a disk layout and differ only in the
    // template, so a VM created with the wrong one can be switched.
    const switchable = cfg.os_type === "Linux" || cfg.os_type === "Windows";
    modifyOsLabelEl.hidden = modifyOsHintEl.hidden = !switchable;
    if (switchable) modifyForm.os_type.value = cfg.os_type;
    modifyExtraDiskSizes = [...(cfg.extra_disk_sizes || [])];
    renderModifyExtraDiskList();

    const isoFilesAvailable = await callAPIJSON("/api/isos");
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
    await callAPI(`/api/vms/${encodeURIComponent(modifyVmName)}/modify`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        cores: Number(modifyForm.cores.value),
        threads: Number(modifyForm.threads.value),
        ram_gb: Number(modifyForm.ram_gb.value),
        extra_disk_sizes: modifyExtraDiskSizes,
        iso_files: modifyIsoFiles,
        os_type: modifyOsLabelEl.hidden ? undefined : modifyForm.os_type.value,
      }),
    });
    modifyDialog.close();
    poll();
  } catch (err) {
    modifyErrorEl.textContent = `Failed to modify ${modifyVmName}: ${err.message}`;
    modifyErrorEl.hidden = false;
  }
});

modifyCancelBtn.addEventListener("click", () => modifyDialog.close());
