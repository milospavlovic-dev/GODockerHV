// Hosts manager — remote machines VMs can run on, reached over SSH (Docker's
// own ssh:// transport, the same thing `docker -H ssh://...`/`docker context`
// use — no separate agent needed on the remote host, just Docker Engine).
// "This machine" is always available and can't be deleted/tested (there's
// nothing to test — it's the process this dashboard already runs in).
// VM creation on a chosen host isn't wired up yet; this only manages the
// host list itself.
import { showAlert } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml } from "../format.js";

const nodeDialog = document.getElementById("node-dialog");
const nodeListEl = document.getElementById("node-list");
const newNodeNameInput = document.getElementById("new-node-name");
const newNodeSSHHostInput = document.getElementById("new-node-ssh-host");
const newNodePasswordInput = document.getElementById("new-node-password");
const nodeCreateBtn = document.getElementById("node-create-btn");
const nodeCloseBtn = document.getElementById("node-close-btn");
const imageHostsBtn = document.getElementById("image-hosts-btn");

// The dashboard builds one section per host at page load only, so a host
// added or deleted here shows up after a reload, done when the dialog closes.
let hostsChanged = false;

async function reloadNodeList() {
  let nodes;
  try {
    nodes = await callAPIJSON("/api/nodes");
  } catch (err) {
    nodeListEl.innerHTML = `<li>Failed to load: ${escapeHtml(err.message)}</li>`;
    return;
  }
  nodeListEl.innerHTML = "";
  for (const n of nodes) {
    const li = document.createElement("li");
    const span = document.createElement("span");
    // The local node is the one without an SSH host: Node.Builtin never
    // reaches the JSON.
    const local = !n.ssh_host;
    span.textContent = local ? n.name : `${n.name} (${n.ssh_host})`;
    li.appendChild(span);
    if (!local) {
      li.append(" ");
      const testBtn = document.createElement("button");
      testBtn.type = "button";
      testBtn.textContent = "Test connection";
      li.appendChild(testBtn);
      testBtn.addEventListener("click", async () => {
        testBtn.disabled = true;
        try {
          await callAPI(`/api/nodes/${encodeURIComponent(n.name)}/test`, { method: "POST" });
          showAlert(`'${n.name}' is reachable.`);
        } catch (err) {
          showAlert(`'${n.name}' is not reachable: ${err.message}`);
        }
        testBtn.disabled = false;
      });

      li.append(" ");
      const deleteBtn = document.createElement("button");
      deleteBtn.type = "button";
      deleteBtn.dataset.action = "delete";
      deleteBtn.textContent = "Delete";
      li.appendChild(deleteBtn);
      deleteBtn.addEventListener("click", async () => {
        try {
          await callAPI(`/api/nodes/${encodeURIComponent(n.name)}`, { method: "DELETE" });
        } catch (err) {
          showAlert(`Failed to delete host '${n.name}': ${err.message}`);
          return;
        }
        hostsChanged = true;
        reloadNodeList();
      });
    }
    nodeListEl.appendChild(li);
  }
}

imageHostsBtn.addEventListener("click", async () => {
  await reloadNodeList();
  newNodeNameInput.value = "";
  newNodeSSHHostInput.value = "";
  newNodePasswordInput.value = "";
  nodeDialog.showModal();
});

nodeCreateBtn.addEventListener("click", async () => {
  const name = newNodeNameInput.value.trim();
  const sshHost = newNodeSSHHostInput.value.trim();
  const password = newNodePasswordInput.value;
  if (!name || !sshHost) return;
  nodeCreateBtn.disabled = true;
  try {
    await callAPI("/api/nodes", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name, ssh_host: sshHost, password }),
    });
  } catch (err) {
    showAlert(`Failed to add host: ${err.message}`);
    nodeCreateBtn.disabled = false;
    return;
  }
  nodeCreateBtn.disabled = false;
  newNodeNameInput.value = "";
  newNodeSSHHostInput.value = "";
  newNodePasswordInput.value = "";
  hostsChanged = true;
  reloadNodeList();
});

nodeCloseBtn.addEventListener("click", () => nodeDialog.close());
nodeDialog.addEventListener("close", () => {
  if (hostsChanged) location.reload();
});
