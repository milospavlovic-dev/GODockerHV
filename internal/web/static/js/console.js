// A VM's console: noVNC (through this app's console proxy) in a full-page
// frame, so this page, the tab the user is looking at, can answer noVNC's
// password prompt itself. The password never goes into a URL (that shows
// on screen, in the browser's history and its sync), and the dashboard,
// now a background tab whose timers the browser slows down, isn't needed.
import { callAPIJSON } from "./api.js";
import { vmURL } from "./format.js";

const frame = document.getElementById("console-frame");
const query = new URLSearchParams(location.search);
const vm = query.get("vm") || "";
const node = query.get("node") || "";
const base = `${node ? `node/${encodeURIComponent(node)}/` : ""}vm/${encodeURIComponent(vm)}/console/`;

const GIVE_UP_MS = 30000;
const UNHIDE_MS = 3000; // after answering: shows the prompt again if refused

document.title = `${vm} — console`;
frame.src = `/${base}vnc.html?autoconnect=true&path=${encodeURIComponent(base + "websockify")}`;

let password;
callAPIJSON(vmURL({ name: vm, node }, "/vnc-password"))
  .then((r) => (password = r.password || ""))
  .catch(() => (password = ""));

// noVNC's own prompt and status stay hidden until it has been answered.
let hide = null;
const unhide = (delay) => setTimeout(() => hide && hide.remove(), delay);
const until = Date.now() + GIVE_UP_MS;
const timer = setInterval(() => {
  if (Date.now() > until) {
    clearInterval(timer);
    unhide(0);
    return;
  }
  const doc = frame.contentDocument;
  const dlg = doc && doc.getElementById("noVNC_credentials_dlg");
  if (!dlg) return; // not loaded yet
  if (!hide) {
    hide = doc.createElement("style");
    hide.textContent = "#noVNC_credentials_dlg, #noVNC_status { visibility: hidden !important; }";
    doc.head.appendChild(hide);
  }
  if (password === "") {
    clearInterval(timer);
    unhide(0);
    return;
  }
  if (password === undefined || !dlg.classList.contains("noVNC_open")) return;
  clearInterval(timer);
  doc.getElementById("noVNC_password_input").value = password;
  doc.getElementById("noVNC_credentials_button").click();
  unhide(UNHIDE_MS);
}, 25);

// The desktop app quits when its dashboard tab closes; an open console
// keeps it up, and on closing asks for the same shutdown the dashboard does
// (with a longer grace, see consoleClosedGrace).
callAPIJSON("/api/session")
  .then((s) => {
    if (s.auth) return;
    setInterval(() => fetch("/static/logo.svg", { method: "HEAD", cache: "no-store" }).catch(() => {}), 1500);
    addEventListener("pagehide", () => navigator.sendBeacon("/api/shutdown?from=console"));
  })
  .catch(() => {});
