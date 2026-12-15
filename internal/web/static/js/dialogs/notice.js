// The app's own alert/confirm/prompt, in the look of its other dialogs.
// One dialog, shown for one question at a time (later calls wait their
// turn). Esc or closing always means "no": a question whose answer
// matters either way (e.g. back up first or not) gets a third button.
import { escapeHtml } from "../format.js";

const dialog = document.getElementById("notice-dialog");
const titleEl = document.getElementById("notice-title");
const bodyEl = document.getElementById("notice-body");
const inputEl = document.getElementById("notice-input");
const buttonsEl = document.getElementById("notice-buttons");

let queue = Promise.resolve();

function textHTML(message) {
  return String(message)
    .split("\n\n")
    .map((p) => `<p>${escapeHtml(p).replaceAll("\n", "<br>")}</p>`)
    .join("");
}

// ask shows message with the given buttons ({label, value, primary,
// danger}) and resolves with the value of the one pressed, or null. With
// input, the value of a primary button is the text typed (starting as
// value).
export function ask(message, { title = "", buttons, input = false, value = "" } = {}) {
  const run = () =>
    new Promise((resolve) => {
      titleEl.textContent = title;
      titleEl.hidden = !title;
      bodyEl.innerHTML = textHTML(message);
      inputEl.hidden = !input;
      inputEl.value = value;
      buttonsEl.innerHTML = "";
      let answer = null;
      let focus = null;
      for (const b of buttons) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.textContent = b.label;
        if (b.primary) btn.classList.add("notice-primary");
        if (b.danger) btn.classList.add("notice-danger");
        btn.addEventListener("click", () => {
          answer = input && b.primary ? inputEl.value : b.value;
          dialog.close();
        });
        buttonsEl.appendChild(btn);
        // A dangerous question starts on the safe answer.
        if (b.value === null && buttons.some((x) => x.danger)) focus = btn;
        if (b.primary && !focus) focus = btn;
      }
      inputEl.onkeydown = (e) => {
        if (e.key !== "Enter") return;
        e.preventDefault();
        answer = inputEl.value;
        dialog.close();
      };
      dialog.addEventListener("close", () => resolve(answer), { once: true });
      dialog.showModal();
      (input ? inputEl : focus || buttonsEl.lastElementChild).focus();
    });
  const result = queue.then(run);
  queue = result.catch(() => {});
  return result;
}

export function showAlert(message, title = "") {
  return ask(message, { title, buttons: [{ label: "OK", value: true, primary: true }] });
}

export async function askConfirm(message, { title = "", ok = "OK", danger = false } = {}) {
  const v = await ask(message, {
    title,
    buttons: [
      { label: "Cancel", value: null },
      { label: ok, value: true, primary: !danger, danger },
    ],
  });
  return v === true;
}

export function askText(message, { title = "", ok = "OK", danger = false, value = "" } = {}) {
  return ask(message, {
    title,
    input: true,
    value,
    buttons: [
      { label: "Cancel", value: null },
      { label: ok, value: true, primary: true, danger },
    ],
  });
}
