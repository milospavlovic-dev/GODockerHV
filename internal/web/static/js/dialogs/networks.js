// Network Manager — named virtual networks VMs can be assigned to so their
// guests can reach each other (an extra QEMU socket/multicast NIC per VM on
// the same network). "Docker" is the built-in default: no extra NIC, today's
// isolated-per-VM behavior. lastNetworks feeds both this dialog and the
// per-row network dropdown in every host-section.js's renderRows().
import { showAlert } from "./notice.js";
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml } from "../format.js";
import { loadSharedAddresses } from "./shared-addresses.js";
import { lastVMs, renderAllSections } from "../host-sections.js";

export let lastNetworks = [];

const networkDialog = document.getElementById("network-dialog");
const networkListEl = document.getElementById("network-list");
const newNetworkNameInput = document.getElementById("new-network-name");
const newNetworkAddrInput = document.getElementById("new-network-addr");
const newNetworkPortInput = document.getElementById("new-network-port");
const networkCreateBtn = document.getElementById("network-create-btn");
const networkCloseBtn = document.getElementById("network-close-btn");
const imageNetworkBtn = document.getElementById("image-network-btn");

export async function reloadNetworkList() {
  try {
    lastNetworks = await callAPIJSON("/api/networks");
  } catch (err) {
    networkListEl.innerHTML = `<li>Failed to load: ${escapeHtml(err.message)}</li>`;
    return;
  }
  networkListEl.innerHTML = "";
  for (const n of lastNetworks) {
    const li = document.createElement("li");
    const detail = n.iface ? ` (via ${n.iface})` : !n.builtin ? ` (${n.mcast_addr}:${n.mcast_port})` : "";
    const span = document.createElement("span");
    span.textContent = n.name + detail;
    li.appendChild(span);
    if (!n.builtin) {
      li.append(" ");
      const button = document.createElement("button");
      button.type = "button";
      button.dataset.action = "delete";
      button.textContent = "Delete";
      li.appendChild(button);
      button.addEventListener("click", async () => {
        try {
          await callAPI(`/api/networks/${encodeURIComponent(n.name)}`, { method: "DELETE" });
        } catch (err) {
          showAlert(`Failed to delete network '${n.name}': ${err.message}`);
          return;
        }
        reloadNetworkList();
      });
    }
    networkListEl.appendChild(li);
  }
  for (const name of remoteNetworks.keys()) loadRemoteNetworks(name);
  // Options in the dashboard's per-row network dropdown come from
  // lastNetworks — re-render immediately so a create/delete here shows up
  // without waiting for the next 3s poll tick.
  if (lastVMs.length) renderAllSections();
}

// A remote host's list also has the custom networks its own GODockerHV
// made (a cluster made there keeps its network only there).
const remoteNetworks = new Map();

export const hasRemoteNetworks = (nodeName) => remoteNetworks.has(nodeName);

export async function loadRemoteNetworks(nodeName) {
  try {
    remoteNetworks.set(nodeName, await callAPIJSON(`/api/networks?node=${encodeURIComponent(nodeName)}`));
  } catch (_) {
    return;
  }
  if (lastVMs.length) renderAllSections();
}

// A VM whose network neither list knows still shows that network (marked),
// never the first option: Save would otherwise quietly move it to Docker.
// This app finds the LAN card for "Local network" only on its own machine,
// so on another host that choice is made in that host's own GODockerHV.
export const REMOTE_LAN_LABEL = "Local network (set it in that host's own GODockerHV)";

export function networkOptionsHTML(current, node) {
  const cur = current || "Docker";
  const remote = !!node.ssh_host;
  if (remote && !remoteNetworks.has(node.name)) {
    return `<option selected>${escapeHtml(cur)}</option>`; // its list isn't read yet
  }
  const names = (remote ? remoteNetworks.get(node.name) : lastNetworks).map((n) => n.name)
    .filter((n) => !remote || n !== "Local network");
  const lan = remote
    ? `<option value="Local network" disabled ${cur === "Local network" ? "selected" : ""}>${escapeHtml(REMOTE_LAN_LABEL)}</option>`
    : "";
  const unknown = names.includes(cur) || (remote && cur === "Local network") ? ""
    : `<option value="${escapeHtml(cur)}" selected>${escapeHtml(cur)} (unknown here)</option>`;
  return unknown + names.map((n) => `<option value="${escapeHtml(n)}" ${n === cur ? "selected" : ""}>${escapeHtml(n)}</option>`).join("") + lan;
}

function nextNetworkSuggestion() {
  const customCount = lastNetworks.filter((n) => !n.builtin).length;
  return { addr: `239.255.0.${customCount + 1}`, port: 10000 + customCount };
}

imageNetworkBtn.addEventListener("click", async () => {
  await reloadNetworkList();
  const suggestion = nextNetworkSuggestion();
  newNetworkNameInput.value = "";
  newNetworkAddrInput.value = suggestion.addr;
  newNetworkPortInput.value = suggestion.port;
  loadSharedAddresses();
  networkDialog.showModal();
});

networkCreateBtn.addEventListener("click", async () => {
  const name = newNetworkNameInput.value.trim();
  const addr = newNetworkAddrInput.value.trim();
  const port = Number(newNetworkPortInput.value);
  if (!name || !addr || !port) return;
  try {
    await callAPI("/api/networks", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name, mcast_addr: addr, mcast_port: port }),
    });
  } catch (err) {
    showAlert(`Failed to create network: ${err.message}`);
    return;
  }
  newNetworkNameInput.value = "";
  reloadNetworkList();
});

networkCloseBtn.addEventListener("click", () => networkDialog.close());
