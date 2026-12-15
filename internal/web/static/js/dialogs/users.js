// Service mode only. Admins manage users here; everyone changes their own
// password from their name at the top right. The server checks every rule
// (the admin's own password, the last admin, not yourself); the page only
// leaves out what would be refused.
import { callAPI, callAPIJSON } from "../api.js";
import { session } from "../session.js";
import { showAlert } from "./notice.js";

const usersBtn = document.getElementById("users-btn");
const usersDialog = document.getElementById("users-dialog");
const usersError = document.getElementById("users-error");
const usersBody = document.getElementById("users-body");
const usersAddBtn = document.getElementById("users-add-btn");
const usersCloseBtn = document.getElementById("users-close-btn");
const formDialog = document.getElementById("user-form-dialog");
const form = document.getElementById("user-form");
const formTitle = document.getElementById("user-form-title");
const formError = document.getElementById("user-form-error");
const formHint = document.getElementById("user-form-hint");
const formOk = document.getElementById("user-form-ok");
const formCancel = document.getElementById("user-form-cancel");

let current = null;

function showError(el, msg) {
  el.textContent = msg;
  el.hidden = !msg;
}

async function load() {
  try {
    const users = await callAPIJSON("/api/users");
    showError(usersError, "");
    usersBody.replaceChildren(...users.map(row));
  } catch (err) {
    showError(usersError, `Failed to read the users: ${err.message}`);
  }
}

function button(label, onClick) {
  const b = document.createElement("button");
  b.type = "button";
  b.textContent = label;
  b.addEventListener("click", onClick);
  return b;
}

function row(u) {
  const tr = document.createElement("tr");
  const name = document.createElement("td");
  name.textContent = u.name;
  const role = document.createElement("td");
  role.textContent = u.role;
  const actions = document.createElement("td");
  if (u.name === session.user) {
    const you = document.createElement("span");
    you.className = "users-you";
    you.textContent = "you";
    name.appendChild(you);
  } else {
    actions.append(
      button("Change role", () => openForm(changeRole(u))),
      button("Reset password", () => openForm(resetPassword(u))),
      button("Delete", () => openForm(deleteUser(u))),
    );
  }
  tr.append(name, role, actions);
  return tr;
}

const addUser = {
  title: "Add user",
  fields: ["name", "role", "password", "admin"],
  ok: "Add",
  send: (v) =>
    callAPI("/api/users", { method: "POST", body: JSON.stringify({ name: v.name, role: v.role, password: v.password, admin_password: v.admin_password }) }),
};

function changeRole(u) {
  return {
    title: `Role of ${u.name}`,
    fields: ["role", "admin"],
    role: u.role,
    ok: "Change",
    hint: "Takes effect at once, also in sessions already open.",
    send: (v) => callAPI(`/api/users/${encodeURIComponent(u.name)}/role`, { method: "POST", body: JSON.stringify({ role: v.role, admin_password: v.admin_password }) }),
  };
}

function resetPassword(u) {
  return {
    title: `New password for ${u.name}`,
    fields: ["password", "admin"],
    ok: "Reset",
    hint: `${u.name} is logged out everywhere and logs in with the new password.`,
    send: (v) => callAPI(`/api/users/${encodeURIComponent(u.name)}/password`, { method: "POST", body: JSON.stringify({ password: v.password, admin_password: v.admin_password }) }),
  };
}

function deleteUser(u) {
  return {
    title: `Delete ${u.name}?`,
    fields: ["admin"],
    ok: "Delete",
    danger: true,
    hint: `${u.name} (${u.role}) can no longer log in, and open sessions end now.`,
    send: (v) => callAPI(`/api/users/${encodeURIComponent(u.name)}`, { method: "DELETE", body: JSON.stringify({ admin_password: v.admin_password }) }),
  };
}

const ownPassword = {
  title: "Change your password",
  fields: ["old", "password"],
  ok: "Change",
  hint: "Your other sessions end; this one stays logged in.",
  send: (v) => callAPI("/api/me/password", { method: "POST", body: JSON.stringify({ old_password: v.old_password, password: v.password }) }),
  done: () => showAlert("Your password is changed."),
};

function openForm(action) {
  current = action;
  form.reset();
  formTitle.textContent = action.title;
  showError(formError, "");
  formHint.textContent = action.hint || "";
  formHint.hidden = !action.hint;
  for (const label of form.querySelectorAll("label[data-field]")) {
    label.hidden = !action.fields.includes(label.dataset.field);
  }
  if (action.role) form.elements.role.value = action.role;
  formOk.textContent = action.ok;
  formOk.classList.toggle("danger", !!action.danger);
  formDialog.showModal();
  form.querySelector("label:not([hidden]) input, label:not([hidden]) select").focus();
}

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  const v = Object.fromEntries(new FormData(form));
  if (current.fields.includes("password") && v.password !== v.password2) {
    showError(formError, "The two new passwords differ.");
    return;
  }
  formOk.disabled = true;
  try {
    await current.send(v);
    formDialog.close();
    if (current.done) current.done();
    if (usersDialog.open) load();
  } catch (err) {
    showError(formError, err.message);
  } finally {
    formOk.disabled = false;
  }
});

formCancel.addEventListener("click", () => formDialog.close());
usersBtn.addEventListener("click", () => {
  usersDialog.showModal();
  load();
});
usersAddBtn.addEventListener("click", () => openForm(addUser));
usersCloseBtn.addEventListener("click", () => usersDialog.close());

export function changeOwnPassword() {
  openForm(ownPassword);
}
