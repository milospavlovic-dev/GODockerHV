// New stack and Edit stack: one compose.yaml in its own folder under the
// host's Stacks folder. The simple form only writes a compose file into
// the editor, so both ways end in the same file, which the user sees
// before it runs.
import { callAPI, callAPIJSON } from "../api.js";
import { escapeHtml } from "../format.js";
import { runComposeLog } from "./compose-log.js";
import { showAlert } from "./notice.js";
import { poll } from "../host-sections.js";

const dialog = document.getElementById("stack-editor-dialog");
const titleEl = document.getElementById("stack-editor-title");
const nameEl = document.getElementById("stack-editor-name");
const formEl = document.getElementById("stack-editor-form");
const fileEl = document.getElementById("stack-editor-file");
const contentEl = document.getElementById("stack-editor-content");
const errorEl = document.getElementById("stack-editor-error");
const cancelBtn = document.getElementById("stack-editor-cancel");
const saveBtn = document.getElementById("stack-editor-save");
const deployBtn = document.getElementById("stack-editor-deploy");
const imageEl = document.getElementById("stack-form-image");
const portsEl = document.getElementById("stack-form-ports");
const envEl = document.getElementById("stack-form-env");
const dataEl = document.getElementById("stack-form-data");
const generateBtn = document.getElementById("stack-form-generate");
const searchEl = document.getElementById("stack-form-search");
const searchBtn = document.getElementById("stack-form-search-btn");
const resultsEl = document.getElementById("stack-form-results");
const tagEl = document.getElementById("stack-form-tag");

const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,62}$/;

// Where the common web servers listen and keep the site, filled into the
// form when those fields are still empty.
const KNOWN_IMAGES = {
  nginx: { port: "8080:80", data: "/usr/share/nginx/html" },
  httpd: { port: "8080:80", data: "/usr/local/apache2/htdocs" },
  caddy: { port: "8080:80", data: "/usr/share/caddy" },
};

// What the dialog is working on: { node, name, hash } for Edit, { node }
// for New.
let current = null;

function showError(message) {
  errorEl.textContent = message;
  errorEl.hidden = !message;
}

function lines(text) {
  return text
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);
}

// JSON strings are valid YAML scalars, so every value is written quoted.
// Compose would still replace $NAME in them; $$ is a plain $.
export function composeFromForm({ service, image, ports, env, data }) {
  const out = ["services:", `  ${service}:`, `    image: ${JSON.stringify(image)}`, "    restart: unless-stopped"];
  if (ports.length) out.push("    ports:", ...ports.map((p) => `      - ${JSON.stringify(p)}`));
  if (env.length) out.push("    environment:", ...env.map((e) => `      - ${JSON.stringify(e.replaceAll("$", "$$$$"))}`));
  if (data) out.push("    volumes:", `      - ${JSON.stringify(`./data:${data}`)}`);
  return out.join("\n") + "\n";
}

// --- Docker Hub search ---------------------------------------------------

async function search() {
  const term = searchEl.value.trim();
  if (!term) return;
  resultsEl.hidden = false;
  resultsEl.innerHTML = `<li class="hint">Searching Docker Hub…</li>`;
  let hits;
  try {
    hits = await callAPIJSON(`/api/images/search?node=${encodeURIComponent(current.node.name)}&q=${encodeURIComponent(term)}`);
  } catch (err) {
    resultsEl.innerHTML = `<li class="error">${escapeHtml(err.message)}</li>`;
    return;
  }
  if (!hits.length) {
    resultsEl.innerHTML = `<li class="hint">Nothing found for “${escapeHtml(term)}”.</li>`;
    return;
  }
  resultsEl.innerHTML = "";
  for (const h of hits) {
    const li = document.createElement("li");
    li.innerHTML = `<span class="hit-name">${escapeHtml(h.name)}</span>${h.official ? `<span class="hit-official">✔ official</span>` : ""}<span class="hit-stars">★ ${h.stars}</span><span class="hit-desc">${escapeHtml(h.description || "")}</span>`;
    li.addEventListener("click", () => pick(h.name, li));
    resultsEl.appendChild(li);
  }
}

let picks = 0;

async function pick(name, li) {
  const mine = ++picks;
  resultsEl.querySelectorAll("li").forEach((x) => x.classList.toggle("picked", x === li));
  imageEl.value = `${name}:latest`;
  const known = KNOWN_IMAGES[name];
  if (known && !portsEl.value.trim()) portsEl.value = known.port;
  if (known && !dataEl.value.trim()) dataEl.value = known.data;
  tagEl.hidden = false;
  tagEl.innerHTML = `<option>Loading versions…</option>`;
  let tags;
  try {
    tags = await callAPIJSON(`/api/images/tags?repo=${encodeURIComponent(name)}`);
  } catch (err) {
    if (mine !== picks) return;
    tagEl.innerHTML = `<option>latest</option>`;
    showError(`Versions could not be read (${err.message}); latest is used, or type the tag after the name.`);
    return;
  }
  if (mine !== picks) return; // another image was picked meanwhile
  if (!tags.includes("latest")) tags.unshift("latest");
  tagEl.innerHTML = "";
  for (const t of tags) tagEl.add(new Option(t, t));
  tagEl.value = "latest";
  tagEl.onchange = () => (imageEl.value = `${name}:${tagEl.value}`);
}

searchBtn.addEventListener("click", search);
searchEl.addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    search();
  }
});
imageEl.addEventListener("input", () => (tagEl.hidden = true));

// --- Form → compose.yaml ------------------------------------------------

// Writes the form into the editor; false (with the reason shown) when the
// form is not complete.
function generate() {
  const image = imageEl.value.trim();
  if (!image) {
    showError("The form needs at least an image: search Docker Hub above or type one.");
    searchEl.focus();
    return false;
  }
  const bad = lines(portsEl.value).find((p) => !/^(\d{1,3}(\.\d{1,3}){3}:)?\d{1,5}:\d{1,5}(\/(tcp|udp))?$/.test(p));
  if (bad) {
    showError(`Port "${bad}" is not host:container (e.g. 8080:80).`);
    return false;
  }
  const data = dataEl.value.trim();
  if (data && !data.startsWith("/")) {
    showError("The data folder is a path inside the container, starting with /.");
    return false;
  }
  showError("");
  const service = NAME_RE.test(nameEl.value.trim()) ? nameEl.value.trim() : "app";
  contentEl.value = composeFromForm({ service, image, ports: lines(portsEl.value), env: lines(envEl.value), data });
  return true;
}

generateBtn.addEventListener("click", () => {
  if (generate()) contentEl.focus();
});

function reset() {
  showError("");
  for (const el of [imageEl, portsEl, envEl, dataEl, searchEl]) el.value = "";
  resultsEl.hidden = true;
  resultsEl.innerHTML = "";
  tagEl.hidden = true;
  formEl.open = false;
  saveBtn.disabled = deployBtn.disabled = false;
}

export function openNewStack(node) {
  reset();
  current = { node };
  dialog.classList.add("creating");
  titleEl.textContent = `New stack on ${node.name}`;
  nameEl.value = "";
  nameEl.disabled = false;
  formEl.hidden = false;
  formEl.open = true;
  fileEl.textContent = "compose.yaml";
  contentEl.value = "";
  dialog.showModal();
  nameEl.focus();
}

export async function openEditStack(node, name) {
  let file;
  try {
    file = await callAPIJSON(`/api/compose/${encodeURIComponent(name)}/file?node=${encodeURIComponent(node.name)}`);
  } catch (err) {
    showAlert(`Failed to open ${name}: ${err.message}`);
    return;
  }
  reset();
  current = { node, name, hash: file.hash };
  dialog.classList.remove("creating");
  titleEl.textContent = `Edit stack ${name}`;
  nameEl.value = name;
  nameEl.disabled = true;
  formEl.hidden = true;
  fileEl.textContent = file.file;
  contentEl.value = file.content;
  dialog.showModal();
  contentEl.focus();
}

async function save(deploy) {
  const { node } = current;
  const name = current.name || nameEl.value.trim();
  if (!NAME_RE.test(name)) {
    showError("Name: 1-63 lower-case letters, digits, - or _, starting with a letter or digit.");
    nameEl.focus();
    return;
  }
  // Filled in the form but never pressed "Write compose.yaml below":
  // write it now rather than refuse.
  if (!contentEl.value.trim() && !current.name && imageEl.value.trim() && !generate()) return;
  if (!contentEl.value.trim()) {
    showError("The compose file is empty: fill in the simple form above, or paste a compose file.");
    return;
  }
  showError("");
  saveBtn.disabled = deployBtn.disabled = true;
  try {
    if (current.name) {
      await callAPI(`/api/compose/${encodeURIComponent(name)}/file?node=${encodeURIComponent(node.name)}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ content: contentEl.value, hash: current.hash }),
      });
    } else {
      await callAPI("/api/compose", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ node: node.name, name, content: contentEl.value }),
      });
    }
  } catch (err) {
    showError(err.message);
    saveBtn.disabled = deployBtn.disabled = false;
    return;
  }
  dialog.close();
  if (deploy) {
    await runComposeLog(`Deploy ${name}`, `/api/compose/${encodeURIComponent(name)}/deploy?node=${encodeURIComponent(node.name)}`);
  }
  poll();
}

saveBtn.addEventListener("click", () => save(false));
deployBtn.addEventListener("click", () => save(true));
cancelBtn.addEventListener("click", () => dialog.close());
