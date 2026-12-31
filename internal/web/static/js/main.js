import { loadSession, session } from "./session.js";
import { initSections, poll, pollTick } from "./host-sections.js";
import { reloadNetworkList } from "./dialogs/networks.js";
import "./dialogs/shared-addresses.js";
import "./dialogs/hosts.js";
import "./dialogs/clean.js";
import "./dialogs/netmap.js";
import "./dialogs/autostart.js";
import "./dialogs/audit.js";
import "./dialogs/clusters.js";
import "./wizard.js";

const POLL_INTERVAL_MS = 3000;

await loadSession();
await initSections();
poll();
setInterval(pollTick, POLL_INTERVAL_MS);

reloadNetworkList();

// Tell the server to shut down the moment this tab actually closes, rather
// than letting it infer that from missed polls — background tabs get their
// timers throttled by the browser, which made mere unfocus look like a
// closed tab and killed the server out from under the user.
//
// Both pagehide and beforeunload fire the same beacon: closing the whole
// browser (not just this tab) doesn't reliably deliver pagehide on every
// browser/OS combination, and a missed beacon means falling back to
// WatchIdle's 5-minute poll-timeout instead of an instant shutdown.
// beforeunload is the belt to pagehide's suspenders — whichever fires
// first sends the beacon, the second call is a harmless no-op against an
// already-stopped server.
// A service (session.auth) never shuts down with a tab.
if (!session.auth) {
  window.addEventListener("pagehide", () => {
    navigator.sendBeacon("/api/shutdown");
  });
  window.addEventListener("beforeunload", () => {
    navigator.sendBeacon("/api/shutdown");
  });
}

document.getElementById("reload-btn").addEventListener("click", () => location.reload());
