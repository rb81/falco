// Falco web UI: modal dialogs (generic, confirm and prompt).
"use strict";

// openDialog shows content in a modal <dialog> and resolves with what the
// content passes to close(). Escape or the close button resolves with null.
function openDialog(title, build, wide) {
  return new Promise((resolve) => {
    const titleId = nextId("dlg-title");
    const dlg = h("dialog", { class: "dialog" + (wide ? " wide" : ""), "aria-labelledby": titleId });
    const done = (v) => { if (dlg.open) dlg.close(); dlg.remove(); resolve(v); };
    dlg.addEventListener("cancel", (e) => { e.preventDefault(); done(null); });
    dlg.addEventListener("click", (e) => { if (e.target === dlg) done(null); });
    dlg.append(h("div", { class: "dialog-head" }, h("h2", { id: titleId }, title), iconButton("x", "Close", () => done(null))), build(done));
    document.body.append(dlg);
    dlg.showModal();
  });
}

// dialogFoot is the right-aligned button row at the bottom of a dialog:
// Cancel (ghost) first, the main action last.
function dialogFoot(...buttons) { return h("div", { class: "row end" }, buttons.flat().filter(Boolean)); }

// confirmDialog asks a yes/no question and focuses Cancel for dangerous actions.
async function confirmDialog(title, body, confirmLabel, danger) {
  const ok = await openDialog(title, (done) => h("div", { class: "dialog-body" },
    h("p", {}, body),
    dialogFoot(button("Cancel", () => done(null), "ghost", { autofocus: !!danger }),
      button(confirmLabel || "Confirm", () => done(true), danger ? "danger" : "primary", { autofocus: !danger }))));
  return ok === true;
}

// promptDialog asks for one line of text. It resolves with the text or null.
async function promptDialog(title, label, value, maxlength) {
  return openDialog(title, (done) => {
    const inp = input("text", value, { maxlength: maxlength || 120 });
    const form = h("form", { class: "dialog-body" }, field(label, inp),
      dialogFoot(button("Cancel", () => done(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
    form.addEventListener("submit", (e) => { e.preventDefault(); done(inp.value); });
    setTimeout(() => inp.select(), 0);
    return form;
  });
}
