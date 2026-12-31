import { callAPIJSON, POLL } from "./api.js";
import { createHostSection } from "./host-section.js";
import { openWizard } from "./wizard.js";
import { openNetmap } from "./dialogs/netmap.js";
import { openAutostart } from "./dialogs/autostart.js";

const containerEl = document.getElementById("host-sections");
const templateEl = document.getElementById("host-section-template");
const localHostActionsEl = document.getElementById("local-host-actions");
const imageBarEl = document.getElementById("image-bar");

let round = null; // the poll under way
let again = false;
export let lastVMs = [];
let lastStacks = [];
let sections = [];

// Sections are built once at page load from a single /api/nodes fetch;
// the Hosts dialog reloads the page when it closes after a change.
export async function initSections() {
  let nodes;
  try {
    nodes = await callAPIJSON("/api/nodes");
  } catch (err) {
    containerEl.textContent = `Failed to load hosts: ${err.message}`;
    return;
  }
  for (const node of nodes) {
    const clone = templateEl.content.cloneNode(true);
    const sectionEl = clone.querySelector(".host-section");
    containerEl.appendChild(clone);
    // The local node's New/Networks buttons live outside the template as
    // a real, always-in-document element (see index.html) so wizard.js's
    // and dialogs/networks.js's own getElementById lookups — which run at
    // module-load time, before this ever fires — keep working regardless
    // of load order; here it's just moved into place.
    if (!node.ssh_host) {
      localHostActionsEl.hidden = false;
      sectionEl.querySelector(".host-actions").replaceWith(localHostActionsEl);
    } else {
      sectionEl.querySelector(".host-actions").replaceWith(remoteHostActions(node));
    }
    sections.push(createHostSection(node, sectionEl));
  }
}

// The same three buttons as the local section's, for this host: the
// networks list is the app's own and shared by every host; the map and the
// wizard open on this host.
function remoteHostActions(node) {
  const actions = localHostActionsEl.cloneNode(true);
  actions.removeAttribute("id");
  actions.hidden = false;
  for (const btn of actions.querySelectorAll("button")) {
    const id = btn.id;
    btn.removeAttribute("id");
    btn.classList.add(`${id}-like`);
    if (id === "image-network-btn") btn.addEventListener("click", () => document.getElementById(id).click());
    if (id === "netmap-btn") btn.addEventListener("click", () => openNetmap(node.name));
    if (id === "autostart-btn") btn.addEventListener("click", () => openAutostart(node.name));
    if (id === "new-vm-btn") btn.addEventListener("click", () => openWizard(node.name));
  }
  return actions;
}

export function renderAllSections() {
  sections.forEach((s) => s.renderVMs(lastVMs));
}

// Measures the actual rendered height of image-bar (its content — buttons —
// makes it taller than host-bar's plain text) and applies it to every
// section's host-bar, so they all match exactly regardless of font/OS
// rendering differences, instead of guessing a fixed CSS min-height.
function matchAllHostBarHeights() {
  const height = imageBarEl.offsetHeight + "px";
  document.querySelectorAll(".host-bar").forEach((el) => (el.style.minHeight = height));
}

// poll refreshes everything; asked for while a round is under way (an
// action just finished), it does one more round after it. One round at a
// time: a host that doesn't answer makes them slow, and they would pile up.
export function poll() {
  if (round) {
    again = true;
    return round;
  }
  round = pollOnce().finally(() => {
    round = null;
    if (!again) return;
    again = false;
    poll();
  });
  return round;
}

// pollTick is the periodic refresh: not needed while a round is under way.
export function pollTick() {
  if (!round) poll();
}

async function pollOnce() {
  try {
    lastVMs = await callAPIJSON("/api/vms", POLL);
  } catch (err) {
    sections.forEach((s) => s.showError(`Failed to load VMs: ${err.message}`));
    return;
  }
  renderAllSections();

  // Non-critical like the orphans below: on failure each section keeps its
  // last-known containers.
  try {
    lastStacks = await callAPIJSON("/api/containers", POLL);
    sections.forEach((s) => s.renderStacks(lastStacks));
  } catch (_) {
    // leave last-known containers showing
  }

  // Orphans are fetched once (already tagged per-node, like /api/vms) and
  // split out per section's own Recover badge — non-critical on failure,
  // leave each section's last-known badge count showing.
  try {
    const orphans = await callAPIJSON("/api/vms/orphaned", POLL);
    sections.forEach((s) => s.updateRecoverBadge(orphans.filter((o) => o.node === s.node.name)));
  } catch (_) {
    // leave last-known badges showing
  }

  await Promise.all(sections.map((s) => s.pollHost()));
  matchAllHostBarHeights();
}
