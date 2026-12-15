import { callAPI, callAPIJSON } from "./api.js";
import { changeOwnPassword } from "./dialogs/users.js";

const imageBarEl = document.getElementById("image-bar");

// Desktop mode has no login: everything is allowed. Service mode reports
// the logged-in user; an operator's page hides what only an admin may use
// (the server refuses it either way).
export let session = { auth: false };

export function isAdmin() {
  return !session.auth || session.role === "admin";
}

export async function loadSession() {
  session = await callAPIJSON("/api/session");
  if (!session.auth) return;
  document.body.dataset.role = session.role;
  // The audit log exists only here, and only an admin may read it.
  document.getElementById("audit-btn").hidden = session.role !== "admin";
  document.getElementById("users-btn").hidden = session.role !== "admin";
  const info = document.createElement("span");
  info.id = "session-info";
  const me = document.createElement("button");
  me.type = "button";
  me.className = "session-user";
  me.title = "Change your password";
  me.textContent = `${session.user} (${session.role})`;
  me.addEventListener("click", changeOwnPassword);
  info.appendChild(me);
  const logout = document.createElement("button");
  logout.type = "button";
  logout.textContent = "Log out";
  logout.addEventListener("click", async () => {
    try {
      await callAPI("/api/logout", { method: "POST" });
    } finally {
      location.href = "/login";
    }
  });
  info.appendChild(logout);
  imageBarEl.appendChild(info);
}
