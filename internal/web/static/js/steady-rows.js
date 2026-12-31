// Every poll builds a table's rows anew. steadyRows wraps that so it
// doesn't get in the user's way: it waits while a list in the table is open
// or a mouse button is down on it (a click needs the same element for press
// and release), and gives the keyboard focus back to the same button.
// Rows carry data-key and what can have the focus data-action.
const LONGEST_PRESS_MS = 3000; // a release outside the window never arrives
const LONGEST_LIST_MS = 30000;
const TELLS_OPEN = CSS.supports("selector(:open)");

export function steadyRows(bodyEl, draw) {
  let pressed = false;
  let waiting = false;
  let listUsed = 0; // when a list was last clicked or typed in

  // Where the browser doesn't tell whether a list is open, one just used is.
  const listOpen = (el) => el?.tagName === "SELECT" &&
    (TELLS_OPEN ? el.matches(":open") : Date.now() - listUsed < LONGEST_LIST_MS);

  function redraw() {
    const at = bodyEl.contains(document.activeElement) ? document.activeElement : null;
    if (pressed || listOpen(at)) {
      waiting = true;
      return;
    }
    waiting = false;
    const key = at?.closest("tr")?.dataset.key;
    const action = at?.dataset.action;
    draw();
    if (key && action) {
      const row = [...bodyEl.rows].find((tr) => tr.dataset.key === key);
      row?.querySelector(`[data-action="${action}"]`)?.focus({ preventScroll: true });
    }
  }

  const late = () => setTimeout(() => waiting && redraw());
  const release = () => {
    if (!pressed) return;
    pressed = false;
    late();
  };
  bodyEl.addEventListener("pointerdown", (e) => {
    if (e.target.closest("select")) {
      listUsed = Date.now(); // and its open list may swallow the release
      return;
    }
    pressed = true;
    setTimeout(release, LONGEST_PRESS_MS);
  });
  window.addEventListener("pointerup", release);
  window.addEventListener("pointercancel", release);
  bodyEl.addEventListener("focusout", late);
  bodyEl.addEventListener("keydown", (e) => {
    if (e.target.tagName === "SELECT") listUsed = e.key === "Escape" ? 0 : Date.now();
  });
  bodyEl.addEventListener("change", () => {
    listUsed = 0;
    late();
  });
  return redraw;
}
