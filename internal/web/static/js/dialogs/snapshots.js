// Snapshots — Create/Restore/Delete boot-disk qcow2 snapshots. Mirrors the
// bash app's manage_snapshots() menu loop as a single reusable dialog.
import { showAlert, askConfirm } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";

const snapshotsDialog = document.getElementById("snapshots-dialog");
const snapVmNameEl = document.getElementById("snap-vm-name");
const snapListEl = document.getElementById("snap-list");
const newSnapNameInput = document.getElementById("new-snap-name");
const snapCreateBtn = document.getElementById("snap-create-btn");
const snapCloseBtn = document.getElementById("snap-close-btn");

let snapshotsVmName = null;

async function reloadSnapshots() {
  let snaps;
  try {
    snaps = await callAPIJSON(`/api/vms/${encodeURIComponent(snapshotsVmName)}/snapshots`);
  } catch (err) {
    showAlert(`Failed to load snapshots: ${err.message}`);
    return;
  }
  snapListEl.innerHTML = "";
  if (!snaps || snaps.length === 0) {
    snapListEl.innerHTML = "<li>(none yet)</li>";
    return;
  }
  for (const snap of snaps) {
    const li = document.createElement("li");
    const nameSpan = document.createElement("span");
    nameSpan.textContent = snap;
    const actionsSpan = document.createElement("span");
    actionsSpan.innerHTML = `
      <button type="button" data-action="restore">Restore</button>
      <button type="button" data-action="delete" class="admin-only">Delete</button>
    `;
    li.append(nameSpan, " ", actionsSpan);
    li.querySelector('[data-action="restore"]').addEventListener("click", async () => {
      if (!(await askConfirm(`All changes made after this snapshot was taken will be LOST. This cannot be undone.`, { title: `Restore ${snapshotsVmName} to snapshot ${snap}?`, ok: "Restore", danger: true }))) return;
      try {
        await callAPI(`/api/vms/${encodeURIComponent(snapshotsVmName)}/snapshots/${encodeURIComponent(snap)}/restore`, { method: "POST" });
      } catch (err) {
        showAlert(`Failed to restore: ${err.message}`);
      }
      reloadSnapshots();
    });
    li.querySelector('[data-action="delete"]').addEventListener("click", async () => {
      if (!(await askConfirm(`Permanently delete snapshot ${snap}?`, { title: "Delete snapshot", ok: "Delete", danger: true }))) return;
      try {
        await callAPI(`/api/vms/${encodeURIComponent(snapshotsVmName)}/snapshots/${encodeURIComponent(snap)}`, { method: "DELETE" });
      } catch (err) {
        showAlert(`Failed to delete: ${err.message}`);
      }
      reloadSnapshots();
    });
    snapListEl.appendChild(li);
  }
}

export function openSnapshotsDialog(name) {
  snapshotsVmName = name;
  snapVmNameEl.textContent = name;
  newSnapNameInput.value = "";
  reloadSnapshots();
  snapshotsDialog.showModal();
}

snapCreateBtn.addEventListener("click", async () => {
  const snapName = newSnapNameInput.value.trim();
  if (!snapName) return;
  try {
    await callAPI(`/api/vms/${encodeURIComponent(snapshotsVmName)}/snapshots`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name: snapName }),
    });
    newSnapNameInput.value = "";
  } catch (err) {
    showAlert(`Failed to create snapshot: ${err.message}`);
  }
  reloadSnapshots();
});

snapCloseBtn.addEventListener("click", () => snapshotsDialog.close());
