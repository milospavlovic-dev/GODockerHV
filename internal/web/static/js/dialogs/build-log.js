// Image build/rebuild — every host has its own Docker image cache, so
// status/build are per-node (see host-section.js's refreshImageStatus,
// which owns that section's own Create/Rebuild buttons and status text).
// This module only owns the shared build-log dialog and the two node-
// aware network calls, opened by whichever section's Create/Rebuild was
// clicked.
import { callAPIJSON, withCSRFGuard } from "../api.js";

const buildLogDialog = document.getElementById("build-log-dialog");
const buildLogOutput = document.getElementById("build-log-output");
const buildLogCloseBtn = document.getElementById("build-log-close-btn");

export async function fetchImageStatus(node) {
  return callAPIJSON(`/api/image/status?node=${encodeURIComponent(node.name)}`);
}

export async function runImageBuild(node) {
  buildLogOutput.textContent = "Building… this takes a few minutes (all packages are downloaded fresh).";
  // Disabled until the build actually finishes (success, failure, or a
  // network error) — otherwise a user can close this before the final log
  // ever shows up, missing whether the build succeeded at all.
  buildLogCloseBtn.disabled = true;
  buildLogDialog.showModal();
  try {
    const res = await fetch(`/api/image/build?node=${encodeURIComponent(node.name)}`, withCSRFGuard({ method: "POST" }));
    buildLogOutput.textContent = await res.text();
  } catch (err) {
    buildLogOutput.textContent = `Failed: ${err.message}`;
  } finally {
    buildLogCloseBtn.disabled = false;
  }
}

buildLogCloseBtn.addEventListener("click", () => buildLogDialog.close());
buildLogDialog.addEventListener("cancel", (e) => {
  if (buildLogCloseBtn.disabled) e.preventDefault();
});
