// Snapshots — Create/Restore/Delete boot-disk qcow2 snapshots. Mirrors the
// bash app's manage_snapshots() menu loop as a single reusable dialog.
import { showAlert, askConfirm } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";
import { vmURL } from "../format.js";

const snapshotsDialog = document.getElementById("snapshots-dialog");
const snapVmNameEl = document.getElementById("snap-vm-name");
const snapListEl = document.getElementById("snap-list");
const newSnapNameInput = document.getElementById("new-snap-name");
const snapCreateBtn = document.getElementById("snap-create-btn");
const snapCloseBtn = document.getElementById("snap-close-btn");

let snapshotsVm = null;

async function reloadSnapshots() {
  const vm = snapshotsVm;
  let snaps;
  try {
    snaps = await callAPIJSON(vmURL(snapshotsVm, "/snapshots"));
  } catch (err) {
    if (vm === snapshotsVm) showAlert(`Failed to load snapshots: ${err.message}`);
    return;
  }
  if (vm !== snapshotsVm) return;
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
      if (!(await askConfirm(`All changes made after this snapshot was taken will be LOST. This cannot be undone.`, { title: `Restore ${vm.name} to snapshot ${snap}?`, ok: "Restore", danger: true }))) return;
      try {
        await callAPI(vmURL(vm, `/snapshots/${encodeURIComponent(snap)}/restore`), { method: "POST" });
      } catch (err) {
        showAlert(`Failed to restore: ${err.message}`);
      }
      reloadSnapshots();
    });
    li.querySelector('[data-action="delete"]').addEventListener("click", async () => {
      if (!(await askConfirm(`Permanently delete snapshot ${snap}?`, { title: "Delete snapshot", ok: "Delete", danger: true }))) return;
      try {
        await callAPI(vmURL(vm, `/snapshots/${encodeURIComponent(snap)}`), { method: "DELETE" });
      } catch (err) {
        showAlert(`Failed to delete: ${err.message}`);
      }
      reloadSnapshots();
    });
    snapListEl.appendChild(li);
  }
}

export function openSnapshotsDialog(vm) {
  snapshotsVm = vm;
  snapVmNameEl.textContent = vm.name;
  snapListEl.innerHTML = "<li>Loading…</li>";
  newSnapNameInput.value = "";
  reloadSnapshots();
  snapshotsDialog.showModal();
}

snapCreateBtn.addEventListener("click", async () => {
  const snapName = newSnapNameInput.value.trim();
  if (!snapName) return;
  try {
    await callAPI(vmURL(snapshotsVm, "/snapshots"), {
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
