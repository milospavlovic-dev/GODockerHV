// Folder browser — since a browser can't natively show a picker for a
// remote server's filesystem, this walks /api/browse one directory at a
// time (breadcrumb-style) so the wizard's location fields can be filled in
// graphically instead of typed by hand.
import { showAlert } from "./notice.js";
import { escapeHtml } from "../format.js";
import { callAPIJSON } from "../api.js";

const browseDialog = document.getElementById("browse-dialog");
const browsePathEl = document.getElementById("browse-path");
const browseListEl = document.getElementById("browse-list");
const browseCancelBtn = document.getElementById("browse-cancel-btn");
const browseSelectBtn = document.getElementById("browse-select-btn");

let browseCurrentPath = "";
let browseTargetInput = null;
// "" browses the local machine. wizard.js sets this to whichever host was
// picked in the wizard's step 1 so its Browse buttons navigate that host's
// own filesystem instead of typing a path blind, via
// docker.RemoteReadSubdirs server-side.
let browseNodeName = "";

function joinPath(base, name) {
  return base.endsWith("/") ? base + name : base + "/" + name;
}

let browseLoads = 0;

// orDefault: when path can't be opened, show the default folder instead.
async function browseLoad(path, orDefault) {
  const mine = ++browseLoads;
  let result;
  try {
    const params = new URLSearchParams();
    if (path) params.set("path", path);
    if (browseNodeName) params.set("node", browseNodeName);
    const qs = params.toString();
    result = await callAPIJSON(`/api/browse${qs ? "?" + qs : ""}`);
  } catch (err) {
    if (mine !== browseLoads) return;
    if (orDefault && path) {
      await browseLoad("");
      if (browseCurrentPath) browseListEl.insertAdjacentHTML("afterbegin", `<li class="hint">${escapeHtml(err.message)}</li>`);
      return;
    }
    showAlert(`Could not browse folder: ${err.message}`);
    return;
  }
  if (mine !== browseLoads) return;
  browseCurrentPath = result.path;
  browseSelectBtn.disabled = false;
  browsePathEl.textContent = result.path;
  browseListEl.innerHTML = "";
  if (result.parent) {
    const li = document.createElement("li");
    li.textContent = ".. (up)";
    li.addEventListener("click", () => browseLoad(result.parent));
    browseListEl.appendChild(li);
  }
  for (const d of result.dirs) {
    const li = document.createElement("li");
    li.textContent = d + "/";
    li.addEventListener("click", () => browseLoad(joinPath(result.path, d)));
    browseListEl.appendChild(li);
  }
}

export async function openBrowseDialog(targetInput, nodeName) {
  browseTargetInput = targetInput;
  browseNodeName = nodeName;
  browseCurrentPath = "";
  browsePathEl.textContent = "Loading…";
  browseListEl.innerHTML = "";
  browseSelectBtn.disabled = true;
  browseDialog.showModal();
  await browseLoad(targetInput.value.trim(), true);
}

browseCancelBtn.addEventListener("click", () => browseDialog.close());
browseSelectBtn.addEventListener("click", () => {
  browseTargetInput.value = browseCurrentPath;
  browseTargetInput.dispatchEvent(new Event("change"));
  browseDialog.close();
});
