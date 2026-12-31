// Clean: what Docker takes on a host's disk, and removing what nothing
// uses. The server decides what may go (never VMs, stacks, our helpers,
// the VM image or Rollback copies) and reads the lists again when it
// cleans; this only shows them. Opened per host from its Clean button and
// from its Stacks tab.
import { callAPIJSON } from "../api.js";
import { poll } from "../host-sections.js";

const cleanDialog = document.getElementById("clean-dialog");
const nodeNameEl = document.getElementById("clean-node-name");
const cleanStatusOutput = document.getElementById("clean-status-output");
const unusedRowEl = document.getElementById("clean-unused-row");
const unusedEl = document.getElementById("clean-unused");
const unusedSumEl = document.getElementById("clean-unused-sum");
const unusedListEl = document.getElementById("clean-unused-list");
const cleanCancelBtn = document.getElementById("clean-cancel-btn");
const cleanConfirmBtn = document.getElementById("clean-confirm-btn");

let currentNode = null;

function size(mbs) {
  return mbs >= 1024 ? `${(mbs / 1024).toFixed(1)} GB` : `${mbs} MB`;
}

function total(list) {
  return list.reduce((t, i) => t + i.size_mb, 0);
}

function imageLine(img) {
  return `  ${(img.tags && img.tags.length ? img.tags.join(", ") : img.id).padEnd(48)} ${size(img.size_mb)}`;
}

export async function openCleanDialog(node) {
  currentNode = node;
  nodeNameEl.textContent = node.name;
  cleanStatusOutput.textContent = "Loading…";
  unusedRowEl.hidden = true;
  unusedListEl.hidden = true;
  unusedEl.checked = false;
  cleanConfirmBtn.disabled = true;
  cleanConfirmBtn.hidden = false;
  cleanCancelBtn.textContent = "Cancel";
  cleanDialog.showModal();
  let st;
  try {
    st = await callAPIJSON(`/api/clean/status?node=${encodeURIComponent(node.name)}`);
  } catch (err) {
    if (currentNode === node) cleanStatusOutput.textContent = `Failed to load status: ${err.message}`;
    return;
  }
  if (currentNode !== node) return; // opened for another host meanwhile
  const lines = [
    `Docker takes on this host:`,
    `  images ${size(st.images_mb)} (${st.images_total})   containers ${size(st.containers_mb)} (${st.containers_total})   volumes ${size(st.volumes_mb)}   build cache ${size(st.build_cache_mb)}`,
    ``,
    `Clean now removes:`,
    `  stopped containers: ${st.stopped.length ? st.stopped.map((c) => c.name).join(", ") : "none"}`,
    `  images without a name: ${st.dangling.length ? `${st.dangling.length}, ${size(total(st.dangling))}` : "none"}`,
    `  build cache: ${size(st.build_cache_mb)}`,
  ];
  cleanStatusOutput.textContent = lines.join("\n");
  if (st.unused.length) {
    unusedRowEl.hidden = false;
    unusedSumEl.textContent = `${st.unused.length}, ${size(total(st.unused))}`;
    unusedListEl.textContent = st.unused.map(imageLine).join("\n");
  }
  cleanConfirmBtn.disabled = false;
}

unusedEl.addEventListener("change", () => (unusedListEl.hidden = !unusedEl.checked));

cleanCancelBtn.addEventListener("click", () => cleanDialog.close());

cleanConfirmBtn.addEventListener("click", async () => {
  const node = currentNode;
  let result;
  cleanConfirmBtn.disabled = true;
  unusedRowEl.hidden = true;
  unusedListEl.hidden = true;
  cleanStatusOutput.textContent = "Cleaning…";
  cleanCancelBtn.textContent = "Close";
  try {
    const q = `node=${encodeURIComponent(node.name)}${unusedEl.checked ? "&unused=true" : ""}`;
    const r = await callAPIJSON(`/api/clean?${q}`, { method: "POST" });
    const lines = [
      `Removed ${r.containers_removed.length} container(s) and ${r.images_removed.length} image(s); ${size(r.space_reclaimed_mb)} freed.`,
      ...r.images_removed.map((i) => `  ${i}`),
    ];
    if (r.errors?.length) lines.push("", "Not removed:", ...r.errors.map((e) => `  ${e}`));
    result = lines.join("\n");
  } catch (err) {
    result = `Failed: ${err.message}`;
  }
  if (currentNode === node) {
    cleanStatusOutput.textContent = result;
    cleanConfirmBtn.hidden = true;
  }
  poll();
});
