// VM creation wizard — client-side stepper mirroring the bash app's WIZ_STEP
// state machine (Locations -> System -> Media -> Disk -> Extra disks ->
// CPU/RAM -> Ports -> Confirm), one <section data-step="N"> per step.
import { callAPI, callAPIJSON, POLL } from "./api.js";
import { escapeHtml, normalizeDiskSize, renderRemovableList } from "./format.js";
import { poll } from "./host-sections.js";
import { openBrowseDialog } from "./dialogs/browse.js";
import { REMOTE_LAN_LABEL } from "./dialogs/networks.js";

const NEW_VM_BTN = document.getElementById("new-vm-btn");
const wizardDialog = document.getElementById("wizard-dialog");
const wizardForm = document.getElementById("wizard-form");
const wizardError = document.getElementById("wizard-error");
const wizardBackBtn = document.getElementById("wizard-back-btn");
const wizardNextBtn = document.getElementById("wizard-next-btn");
const wizardCreateBtn = document.getElementById("wizard-create-btn");
const wizardCancelBtn = document.getElementById("wizard-cancel-btn");
const wizardSummary = document.getElementById("wizard-summary");
const wizardStepperEl = document.getElementById("wizard-stepper");
const launchNowCheckbox = document.getElementById("launch-now-checkbox");

const isoListEl = document.getElementById("iso-list");
const isoPickerEl = document.getElementById("iso-picker");
const extraDiskListEl = document.getElementById("extra-disk-list");
const extraDiskSizeInput = document.getElementById("extra-disk-size");

const sourceSelect = document.getElementById("wizard-source");
const mediaIsoEl = document.getElementById("wizard-media-iso");
const mediaCloudEl = document.getElementById("wizard-media-cloud");
const cloudImageSelect = document.getElementById("wizard-cloud-image");
const cloudImageStateEl = document.getElementById("wizard-cloud-image-state");
const cloudDownloadBtn = document.getElementById("wizard-cloud-download-btn");
const cloudKeyPicker = document.getElementById("wizard-cloud-key-picker");
const cloudNetworkSelect = document.getElementById("wizard-cloud-network");
const cloudLipEl = document.getElementById("wizard-cloud-lip");
const cloudCustomEl = document.getElementById("wizard-cloud-custom");

const LOCAL_IP_NETWORK = "Local IP";
const ISO_DISK_DEFAULT = "128";
const CLOUD_DISK_DEFAULT = "20";

const WIZARD_STEPS = 8;
let wizardStep = 1;
let isoFiles = [];
let extraDiskSizes = [];
let cloudImages = [];
let cloudNetworks = [];
let cloudPollTimer = null;

function isCloud() {
  return sourceSelect.value === "cloud";
}

function wizardShowError(msg) {
  wizardError.textContent = msg;
  wizardError.hidden = !msg;
}

function wizardShowStep(n) {
  wizardStep = n;
  wizardShowError("");
  for (const section of wizardForm.querySelectorAll("section[data-step]")) {
    section.classList.toggle("active", Number(section.dataset.step) === n);
  }
  wizardBackBtn.hidden = n === 1;
  wizardNextBtn.hidden = n === WIZARD_STEPS;
  wizardCreateBtn.hidden = n !== WIZARD_STEPS;
  renderWizardStepper(n);
}

function renderWizardStepper(n) {
  let html = "";
  for (let i = 1; i <= WIZARD_STEPS; i++) {
    html += `<span class="dot ${i < n ? "done" : ""} ${i === n ? "active" : ""}"></span>`;
    if (i < WIZARD_STEPS) html += `<span class="step-line ${i < n ? "done" : ""}"></span>`;
  }
  wizardStepperEl.innerHTML = html;
}

function renderIsoList() {
  renderRemovableList(isoListEl, isoFiles, renderIsoList);
}

function renderExtraDiskList() {
  renderRemovableList(extraDiskListEl, extraDiskSizes, renderExtraDiskList);
}

document.getElementById("add-iso-btn").addEventListener("click", () => {
  if (isoPickerEl.value) {
    isoFiles.push(isoPickerEl.value);
    renderIsoList();
  }
});

document.getElementById("add-extra-disk-btn").addEventListener("click", () => {
  const size = extraDiskSizeInput.value.trim();
  if (size) {
    extraDiskSizes.push(normalizeDiskSize(size));
    extraDiskSizeInput.value = "";
    renderExtraDiskList();
  }
});

sourceSelect.addEventListener("change", () => {
  const cloud = isCloud();
  if (cloud) wizardForm.os_type.value = "Linux";
  wizardForm.os_type.disabled = cloud;
  wizardForm.disk_size.value = cloud ? CLOUD_DISK_DEFAULT : ISO_DISK_DEFAULT;
  wizardForm.threads.value = cloud ? "1" : "2";
  wizardForm.ram_gb.value = cloud ? "2" : "8";
});

function cloudSelected() {
  return cloudImages.find((i) => i.key === cloudImageSelect.value);
}

function formatMB(bytes) {
  return `${Math.round(bytes / (1 << 20))} MB`;
}

function renderCloudImageState() {
  const img = cloudSelected();
  cloudDownloadBtn.hidden = true;
  if (!img) {
    cloudImageStateEl.textContent = "";
    return;
  }
  const dl = img.download;
  if (dl && dl.running) {
    cloudImageStateEl.textContent = dl.total
      ? `Downloading… ${formatMB(dl.done)} of ${formatMB(dl.total)}`
      : `Downloading… ${formatMB(dl.done)}`;
    return;
  }
  if (img.downloaded) {
    cloudImageStateEl.textContent = "Downloaded on this host, checksum verified.";
    cloudDownloadBtn.textContent = "Download a newer one";
    cloudDownloadBtn.hidden = false;
    return;
  }
  cloudImageStateEl.textContent = (dl && dl.error ? `Download failed: ${dl.error}. ` : "") +
    "Not on this host yet: it is downloaded once (a few hundred MB) and checked against the official checksum.";
  cloudDownloadBtn.textContent = "Download";
  cloudDownloadBtn.hidden = false;
}

async function loadCloudImages(options) {
  const keep = cloudImageSelect.value;
  cloudImages = await callAPIJSON(`/api/cloud-images?node=${encodeURIComponent(wizardForm.node.value)}`, options);
  cloudImageSelect.innerHTML = cloudImages
    .map((i) => `<option value="${escapeHtml(i.key)}">${escapeHtml(i.name)}</option>`).join("");
  if (keep && cloudImages.some((i) => i.key === keep)) cloudImageSelect.value = keep;
  renderCloudImageState();
  clearTimeout(cloudPollTimer);
  if (cloudImages.some((i) => i.download && i.download.running) && wizardDialog.open) {
    cloudPollTimer = setTimeout(() => loadCloudImages(POLL).catch((err) => wizardShowError(err.message)), 2000);
  }
}

cloudImageSelect.addEventListener("change", renderCloudImageState);

cloudDownloadBtn.addEventListener("click", async () => {
  cloudDownloadBtn.disabled = true;
  try {
    await callAPI(`/api/cloud-images/${encodeURIComponent(cloudImageSelect.value)}/download?node=${encodeURIComponent(wizardForm.node.value)}`, { method: "POST" });
    await loadCloudImages();
  } catch (err) {
    wizardShowError(err.message);
  } finally {
    cloudDownloadBtn.disabled = false;
  }
});

cloudKeyPicker.addEventListener("change", () => {
  if (cloudKeyPicker.value) wizardForm.cloud_ssh_key.value = cloudKeyPicker.value;
});

function renderCloudNetworkFields() {
  const net = cloudNetworks.find((n) => n.name === cloudNetworkSelect.value);
  cloudLipEl.hidden = cloudNetworkSelect.value !== LOCAL_IP_NETWORK;
  cloudCustomEl.hidden = !net || net.builtin;
}

cloudNetworkSelect.addEventListener("change", renderCloudNetworkFields);

async function wizardLoadCloud() {
  await loadCloudImages();
  try {
    const keys = await callAPIJSON("/api/ssh-keys");
    cloudKeyPicker.innerHTML = `<option value="">-- paste below, or pick one --</option>` +
      keys.map((k) => `<option value="${escapeHtml(k.key)}">${escapeHtml(k.file)}</option>`).join("");
    if (!wizardForm.cloud_ssh_key.value && keys.length) {
      cloudKeyPicker.value = keys[0].key;
      wizardForm.cloud_ssh_key.value = keys[0].key;
    }
  } catch (_) {
    // no keys to offer: paste one
  }
  const nodeName = wizardForm.node.value;
  const isLocal = nodeName === "" || nodeName === "This machine";
  cloudNetworks = (await callAPIJSON(isLocal ? "/api/networks" : `/api/networks?node=${encodeURIComponent(nodeName)}`))
    .filter((n) => isLocal || n.name !== "Local network");
  const keep = cloudNetworkSelect.value;
  cloudNetworkSelect.innerHTML = cloudNetworks
    .map((n) => `<option value="${escapeHtml(n.name)}">${escapeHtml(n.name)}</option>`).join("") +
    (isLocal ? "" : `<option disabled>${escapeHtml(REMOTE_LAN_LABEL)}</option>`);
  if (keep && cloudNetworks.some((n) => n.name === keep)) cloudNetworkSelect.value = keep;
  renderCloudNetworkFields();
}

async function wizardLoadMedia() {
  const files = await callAPIJSON(`/api/isos?node=${encodeURIComponent(wizardForm.node.value)}`);
  const options = `<option value="">-- select --</option>` +
    files.map((f) => `<option value="${escapeHtml(f)}">${escapeHtml(f)}</option>`).join("");
  isoPickerEl.innerHTML = options;
  // Picked before the user went back and chose another host.
  isoFiles = isoFiles.filter((f) => files.includes(f));
  renderIsoList();
}

// Populates/relabels the Locations step for whichever host was picked in
// step 1 — "This machine" reuses the existing app-wide config.json
// (unchanged from before hosts existed); any other node reads/writes that
// node's own disks_root/iso_repo (see handleUpdateNode) instead; its
// start.sh bookkeeping folder follows from disks_root (vm.RemoteVMsSubdir).
async function wizardEnterLocationsStep() {
  const nodeName = wizardForm.node.value;
  const isLocal = nodeName === "" || nodeName === "This machine";
  document.getElementById("wizard-locations-hint").textContent = isLocal
    ? "Configured once for this machine, reused for every VM created here."
    : `Configured once for host '${nodeName}' — paths as seen by that host's own filesystem, not this one's.`;

  wizardForm.disks_root.value = "";
  wizardForm.iso_repo.value = "";
  if (isLocal) {
    try {
      const cfg = await callAPIJSON("/api/config");
      wizardForm.disks_root.value = cfg.disks_root || "";
      wizardForm.iso_repo.value = cfg.iso_repo || "";
    } catch (_) {
      // no config yet — leave blank, this step will create it
    }
  } else {
    const nodes = await callAPIJSON("/api/nodes");
    const node = nodes.find((n) => n.name === nodeName);
    if (node) {
      wizardForm.disks_root.value = node.disks_root || "";
      wizardForm.iso_repo.value = node.iso_repo || "";
    }
  }
}

async function wizardLoadPorts() {
  const ports = await callAPIJSON(`/api/wizard/ports?node=${encodeURIComponent(wizardForm.node.value)}`);
  wizardForm.port_vnc.value = ports.vnc;
  wizardForm.port_vnc_raw.value = ports.vnc_raw;
  wizardForm.port_rdp.value = ports.rdp;
  wizardForm.port_ssh.value = ports.ssh;
}

function wizardBuildSummary() {
  const osType = wizardForm.os_type.value;
  let mediaLine = `ISOs: ${isoFiles.join(", ") || "(none)"}`;
  if (isCloud()) {
    const img = cloudSelected();
    const net = cloudNetworkSelect.value === LOCAL_IP_NETWORK
      ? `${LOCAL_IP_NETWORK} ${wizardForm.cloud_lip_ip.value} via ${wizardForm.cloud_lip_gw.value}`
      : cloudNetworkSelect.value + (wizardForm.cloud_address.value && !cloudCustomEl.hidden ? ` ${wizardForm.cloud_address.value}` : "");
    mediaLine = `Cloud image: ${img ? img.name : ""}\n` +
      `User: ${wizardForm.cloud_user.value} (${wizardForm.cloud_ssh_key.value ? "SSH key" : "no key"}${wizardForm.cloud_password.value ? ", password" : ""})\n` +
      `Network: ${net}`;
  }
  wizardSummary.textContent =
    `VM name: ${wizardForm.name.value}\n` +
    `System: ${osType}\n` +
    `Boot disk: ${normalizeDiskSize(wizardForm.disk_size.value)}\n` +
    `Extra disks: ${extraDiskSizes.join(", ") || "(none)"}\n` +
    `${mediaLine}\n` +
    `CPU: cores=${wizardForm.cores.value}, threads=${wizardForm.threads.value}\n` +
    `RAM: ${wizardForm.ram_gb.value} GB\n` +
    `Ports: noVNC=${wizardForm.port_vnc.value}, VNC=${wizardForm.port_vnc_raw.value}, RDP=${wizardForm.port_rdp.value}, SSH=${wizardForm.port_ssh.value}`;
}

// Per-step validation, mirroring each bash step_*() function's checks.
async function wizardValidateStep(n) {
  const fields = wizardForm.querySelectorAll(`section[data-step="${n}"] input, section[data-step="${n}"] select`);
  for (const f of fields) {
    if (f.offsetParent && !f.reportValidity()) return false;
  }
  if (n === 1) {
    if (!wizardForm.name.value) {
      wizardShowError("VM name is required.");
      return false;
    }
    const check = await callAPIJSON(`/api/vms/check-name?name=${encodeURIComponent(wizardForm.name.value)}&node=${encodeURIComponent(wizardForm.node.value)}`);
    if (!check.available) {
      wizardShowError(check.reason || `A VM named '${wizardForm.name.value}' already exists.`);
      return false;
    }
  }
  if (n === 2) {
    const nodeName = wizardForm.node.value;
    const isLocal = nodeName === "" || nodeName === "This machine";
    if (!wizardForm.disks_root.value || !wizardForm.iso_repo.value) {
      wizardShowError("Both the disks folder and the ISO folder are required.");
      return false;
    }
    try {
      if (isLocal) {
        await callAPI("/api/config?create=true", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            disks_root: wizardForm.disks_root.value,
            iso_repo: wizardForm.iso_repo.value,
          }),
        });
      } else {
        await callAPI(`/api/nodes/${encodeURIComponent(nodeName)}`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            disks_root: wizardForm.disks_root.value,
            iso_repo: wizardForm.iso_repo.value,
          }),
        });
      }
    } catch (err) {
      wizardShowError(err.message);
      return false;
    }
  }
  if (n === 3 && isCloud()) {
    const img = cloudSelected();
    if (!img || !img.downloaded || (img.download && img.download.running)) {
      wizardShowError("Download the image first.");
      return false;
    }
    if (!wizardForm.cloud_user.value.trim()) {
      wizardShowError("A user name is required.");
      return false;
    }
    const key = wizardForm.cloud_ssh_key.value.trim();
    const pw = wizardForm.cloud_password.value;
    if (!key && !pw) {
      wizardShowError("Give an SSH key, a password, or both.");
      return false;
    }
    if (pw && pw.length < 8) {
      wizardShowError("The password must have at least 8 characters.");
      return false;
    }
    if (!cloudLipEl.hidden && (!wizardForm.cloud_lip_ip.value.trim() || !wizardForm.cloud_lip_gw.value.trim())) {
      wizardShowError(`${LOCAL_IP_NETWORK} needs an IP address and a gateway.`);
      return false;
    }
  }
  if (n === 4 && isCloud()) {
    const img = cloudSelected();
    if (img && Number(wizardForm.disk_size.value) < img.min_gb) {
      wizardShowError(`${img.name} needs a disk of at least ${img.min_gb} GB.`);
      return false;
    }
  }
  if (n === 4 && !wizardForm.disk_size.value) {
    wizardShowError("Disk size is required.");
    return false;
  }
  return true;
}

wizardNextBtn.addEventListener("click", async () => {
  wizardNextBtn.disabled = true;
  try {
    if (!(await wizardValidateStep(wizardStep))) return;
    const next = wizardStep + 1;
    if (next === 2) await wizardEnterLocationsStep();
    if (next === 3) {
      mediaIsoEl.hidden = isCloud();
      mediaCloudEl.hidden = !isCloud();
      if (isCloud()) await wizardLoadCloud();
      else await wizardLoadMedia();
    }
    if (next === 7) await wizardLoadPorts();
    if (next === 8) wizardBuildSummary();
    wizardShowStep(next);
  } catch (err) {
    wizardShowError(err.message);
  } finally {
    wizardNextBtn.disabled = false;
  }
});

wizardBackBtn.addEventListener("click", () => wizardShowStep(wizardStep - 1));
wizardCancelBtn.addEventListener("click", () => wizardDialog.close());

wizardCreateBtn.addEventListener("click", async () => {
  wizardCreateBtn.disabled = true;
  try {
    const osType = wizardForm.os_type.value;
    const payload = {
      os_type: osType,
      node: wizardForm.node.value,
      name: wizardForm.name.value,
      iso_files: isoFiles,
      disk_size: normalizeDiskSize(wizardForm.disk_size.value),
      extra_disk_sizes: extraDiskSizes,
      cores: Number(wizardForm.cores.value),
      threads: Number(wizardForm.threads.value),
      ram_gb: Number(wizardForm.ram_gb.value),
      port_vnc: Number(wizardForm.port_vnc.value),
      port_vnc_raw: Number(wizardForm.port_vnc_raw.value),
      port_rdp: Number(wizardForm.port_rdp.value),
      port_ssh: Number(wizardForm.port_ssh.value),
      launch_now: launchNowCheckbox.checked,
    };
    if (isCloud()) {
      payload.iso_files = [];
      payload.cloud_image = cloudImageSelect.value;
      payload.cloud_user = wizardForm.cloud_user.value.trim();
      payload.cloud_ssh_key = wizardForm.cloud_ssh_key.value.trim();
      payload.cloud_password = wizardForm.cloud_password.value;
      payload.network = cloudNetworkSelect.value;
      if (!cloudLipEl.hidden) {
        payload.local_ips = [{ ip: wizardForm.cloud_lip_ip.value.trim(), gateway: wizardForm.cloud_lip_gw.value.trim() }];
        payload.cloud_dns = wizardForm.cloud_dns.value.trim();
      }
      if (!cloudCustomEl.hidden && wizardForm.cloud_address.value.trim()) {
        payload.cloud_address = wizardForm.cloud_address.value.trim();
      }
    }
    await callAPI("/api/vms", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    wizardDialog.close();
    poll();
  } catch (err) {
    wizardShowError(err.message);
  } finally {
    wizardCreateBtn.disabled = false;
  }
});

document.querySelectorAll(".browse-btn").forEach((btn) => {
  btn.addEventListener("click", async () => {
    await openBrowseDialog(wizardForm[btn.dataset.target], wizardForm.node.value);
  });
});

NEW_VM_BTN.addEventListener("click", () => openWizard());

// openWizard starts a new VM, on nodeName when a host section's own New VM
// button asked for one.
export async function openWizard(nodeName) {
  wizardForm.reset();
  wizardForm.os_type.disabled = false;
  clearTimeout(cloudPollTimer);
  isoFiles = [];
  extraDiskSizes = [];
  renderIsoList();
  renderExtraDiskList();
  wizardShowStep(1);
  try {
    const nodes = await callAPIJSON("/api/nodes");
    wizardForm.node.innerHTML = nodes.map((n) => `<option value="${escapeHtml(n.name)}">${escapeHtml(n.name)}</option>`).join("");
    if (nodeName) wizardForm.node.value = nodeName;
  } catch (err) {
    wizardShowError(`Failed to load hosts: ${err.message}`);
  }
  wizardDialog.showModal();
}
