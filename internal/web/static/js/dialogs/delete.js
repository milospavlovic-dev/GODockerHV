import { showAlert } from "./notice.js";
import { callAPI } from "../api.js";
import { poll } from "../host-sections.js";

const deleteDialog = document.getElementById("delete-dialog");
const deleteForm = document.getElementById("delete-form");
const deleteVmName = document.getElementById("delete-vm-name");
const deleteClusterWarn = document.getElementById("delete-cluster-warn");

export function openDeleteDialog(name, cluster) {
  deleteVmName.textContent = name;
  deleteClusterWarn.hidden = !cluster;
  deleteClusterWarn.textContent = cluster
    ? `${name} is a node of Kubernetes cluster ${cluster}. Deleting it breaks that cluster; to remove the whole cluster use Clusters → Delete cluster.`
    : "";
  deleteForm.dataset.vmName = name;
  deleteForm.reset();
  deleteDialog.showModal();
}

deleteDialog.addEventListener("close", async () => {
  if (deleteDialog.returnValue !== "delete") return;
  const name = deleteForm.dataset.vmName;
  const deleteFiles = deleteForm.deleteFiles.checked;
  try {
    await callAPI(
      `/api/vms/${encodeURIComponent(name)}?deleteFiles=${deleteFiles}`,
      { method: "DELETE" }
    );
  } catch (err) {
    showAlert(`Failed to delete ${name}: ${err.message}`);
  }
  poll();
});
