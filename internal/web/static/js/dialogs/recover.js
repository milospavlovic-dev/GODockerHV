// Recoverable VMs — bookkeeping folders with a saved vm.json but no matching
// container (e.g. Clean's container prune took the container, left the
// disk). Recreate rebuilds the container from that vm.json; the disk
// itself is never touched. Per-node — see host-section.js's
// updateRecoverBadge, which owns that section's own Recover button/badge
// count — this module only owns the shared dialog, opened via
// openRecoverDialog(node) from whichever section's Recover was clicked.
import { showAlert } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml } from "../format.js";
import { poll } from "../host-sections.js";

const recoverDialog = document.getElementById("recover-dialog");
const recoverListEl = document.getElementById("recover-list");
const recoverCloseBtn = document.getElementById("recover-close-btn");

let currentNode = null;

async function reloadRecoverList() {
  const node = currentNode;
  let orphans;
  try {
    orphans = await callAPIJSON("/api/vms/orphaned");
  } catch (err) {
    if (node === currentNode) recoverListEl.innerHTML = `<li>Failed to load: ${escapeHtml(err.message)}</li>`;
    return;
  }
  if (node !== currentNode) return;
  const forNode = orphans.filter((o) => o.node === node.name);
  recoverListEl.innerHTML = "";
  if (forNode.length === 0) {
    recoverListEl.innerHTML = "<li>(nothing to recover)</li>";
    return;
  }
  for (const o of forNode) {
    const li = document.createElement("li");
    li.innerHTML = `<span>${escapeHtml(o.name)} (${escapeHtml(o.os_type)})</span> <span>
      <button type="button" data-action="recreate">Recreate</button>
    </span>`;
    li.querySelector('[data-action="recreate"]').addEventListener("click", async (e) => {
      e.target.disabled = true;
      try {
        await callAPI(`/api/vms/${encodeURIComponent(o.name)}/recreate`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ launch_now: false, node: o.node }),
        });
      } catch (err) {
        showAlert(`Failed to recreate ${o.name}: ${err.message}`);
        e.target.disabled = false;
        return;
      }
      reloadRecoverList();
      poll();
    });
    recoverListEl.appendChild(li);
  }
}

export function openRecoverDialog(node) {
  currentNode = node;
  recoverListEl.innerHTML = "<li>Loading…</li>";
  reloadRecoverList();
  recoverDialog.showModal();
}

recoverCloseBtn.addEventListener("click", () => recoverDialog.close());
