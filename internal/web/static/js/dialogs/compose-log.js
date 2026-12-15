// Output of a compose action that takes a while (deploy, update, rollback,
// take down, delete): shown when it finishes, like an image build. Close
// stays disabled until then, so the result is never missed.
import { withCSRFGuard } from "../api.js";

const dialog = document.getElementById("compose-log-dialog");
const titleEl = document.getElementById("compose-log-title");
const outputEl = document.getElementById("compose-log-output");
const closeBtn = document.getElementById("compose-log-close-btn");

// Resolves true when the action succeeded.
export async function runComposeLog(title, url, options = { method: "POST" }) {
  titleEl.textContent = title;
  outputEl.textContent = "Working… pulling images can take a few minutes.";
  closeBtn.disabled = true;
  dialog.showModal();
  try {
    const res = await fetch(url, withCSRFGuard(options));
    if (res.status === 401) location.href = "/login";
    outputEl.textContent = (await res.text()) || `HTTP ${res.status}`;
    return res.ok;
  } catch (err) {
    outputEl.textContent = `Failed: ${err.message}`;
    return false;
  } finally {
    closeBtn.disabled = false;
    outputEl.scrollTop = outputEl.scrollHeight;
  }
}

closeBtn.addEventListener("click", () => dialog.close());
dialog.addEventListener("cancel", (e) => {
  if (closeBtn.disabled) e.preventDefault();
});
