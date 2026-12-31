import { showAlert } from "./notice.js";
import { callAPI } from "../api.js";
import { vmURL } from "../format.js";
import { poll } from "../host-sections.js";

const deleteDialog = document.getElementById("delete-dialog");
const deleteForm = document.getElementById("delete-form");
const deleteVmName = document.getElementById("delete-vm-name");
const deleteClusterWarn = document.getElementById("delete-cluster-warn");

let target = null;

export function openDeleteDialog(vm) {
  const { name, cluster } = vm;
  target = vm;
  deleteVmName.textContent = `${name} (${vm.node})`;
  deleteClusterWarn.hidden = !cluster;
  deleteClusterWarn.textContent = cluster
    ? `${name} is a node of Kubernetes cluster ${cluster}. Deleting it breaks that cluster; to remove the whole cluster use Clusters → Delete cluster.`
    : "";
  deleteForm.reset();
  // Kept from the last use; not every browser clears it on Esc.
  deleteDialog.returnValue = "";
  deleteDialog.showModal();
}

deleteDialog.addEventListener("close", async () => {
  if (deleteDialog.returnValue !== "delete") return;
  const vm = target;
  const name = vm.name;
  const deleteFiles = deleteForm.deleteFiles.checked;
  try {
    await callAPI(
      vmURL(vm, "", { deleteFiles }),
      { method: "DELETE" }
    );
  } catch (err) {
    showAlert(`Failed to delete ${name}: ${err.message}`);
  }
  poll();
});
