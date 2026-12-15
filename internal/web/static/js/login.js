import { withCSRFGuard } from "./api.js";

const formEl = document.getElementById("login-form");
const userEl = document.getElementById("login-user");
const passwordEl = document.getElementById("login-password");
const errorEl = document.getElementById("login-error");
const btnEl = document.getElementById("login-btn");

formEl.addEventListener("submit", async (e) => {
  e.preventDefault();
  errorEl.textContent = "";
  btnEl.disabled = true;
  try {
    const res = await fetch("/api/login", withCSRFGuard({
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ user: userEl.value.trim(), password: passwordEl.value }),
    }));
    if (!res.ok) throw new Error((await res.text()) || `HTTP ${res.status}`);
    location.href = "/";
  } catch (err) {
    errorEl.textContent = err.message;
    passwordEl.value = "";
    passwordEl.focus();
  } finally {
    btnEl.disabled = false;
  }
});
