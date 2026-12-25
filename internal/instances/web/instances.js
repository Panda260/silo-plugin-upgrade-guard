"use strict";
const $ = (id) => document.getElementById(id);
let instances = [];
let editing = null; // an instance's ID, "" for a new one, null for none

async function call(path, body) {
  const res = await fetch(path, body === undefined ? { cache: "no-store" } : {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (res.status === 401) throw new Error("Your session has ended. Open this page again from Silo.");
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || "Request failed (" + res.status + ").");
  return data;
}

function showError(err) {
  $("message").textContent = err ? err.message : "";
  $("message").hidden = !err;
}

function el(tag, text, className) {
  const e = document.createElement(tag);
  if (text) e.textContent = text;
  if (className) e.className = className;
  return e;
}

function button(text, label, onClick) {
  const b = el("button", text, "secondary");
  b.type = "button";
  b.setAttribute("aria-label", label);
  b.addEventListener("click", onClick);
  return b;
}

function edit(id) {
  editing = id;
  render();
}

function form(instance) {
  const f = $("form").content.firstElementChild.cloneNode(true);
  const field = f.elements;
  const error = f.querySelector("[role=alert]");
  if (instance) {
    field.kind.value = instance.kind;
    field.name.value = instance.name;
    field.url.value = instance.url;
    field.api_key.placeholder = "Saved. Leave empty to keep it.";
  } else {
    field.api_key.required = true;
  }
  f.querySelector("[data-cancel]").addEventListener("click", () => edit(null));
  const success = f.querySelector("[role=status]");
  const buttons = [f.querySelector("[type=submit]"), f.querySelector("[data-test]")];
  // send tests or saves what the form holds, with pressed showing the progress.
  const send = async (path, pressed, done) => {
    const label = pressed.textContent;
    for (const b of buttons) b.disabled = true;
    pressed.textContent = "Testing…";
    error.hidden = success.hidden = true;
    try {
      done(await call(path, {
        id: instance ? instance.id : "",
        kind: field.kind.value,
        name: field.name.value,
        url: field.url.value,
        api_key: field.api_key.value,
      }));
    } catch (err) {
      error.textContent = err.message;
      error.hidden = false;
    }
    for (const b of buttons) b.disabled = false;
    pressed.textContent = label;
  };
  f.addEventListener("submit", (event) => {
    event.preventDefault();
    send("api/instances/save", buttons[0], (data) => {
      instances = data.instances;
      edit(null);
    });
  });
  buttons[1].addEventListener("click", () => {
    if (!f.reportValidity()) return;
    send("api/instances/test", buttons[1], () => {
      success.textContent = "Connection works. Not saved yet.";
      success.hidden = false;
    });
  });
  return f;
}

function row(instance) {
  const about = el("div", "", "about");
  const state = el("small");
  state.setAttribute("role", "status");
  const show = (note) => {
    state.textContent = instance.error || "Connected" + note;
    state.className = instance.error ? "bad" : "good";
  };
  show("");
  about.append(el("strong", instance.name), el("small", instance.kind + " · " + instance.url), state);
  // Only this row changes, so a form open in another one keeps its input.
  const test = button("Test", "Test " + instance.name, async () => {
    test.disabled = true;
    state.className = "";
    state.textContent = "Testing…";
    try {
      await call("api/instances/test", { id: instance.id, kind: instance.kind, name: instance.name, url: instance.url });
      instance.error = "";
    } catch (err) {
      instance.error = err.message;
    }
    show(", tested at " + new Date().toLocaleTimeString());
    test.disabled = false;
  });
  const remove = button("Remove", "Remove " + instance.name, async () => {
    if (!confirm("Remove " + instance.name + "? Its downloads are no longer held back.")) return;
    remove.disabled = true;
    try {
      instances = (await call("api/instances/remove", { id: instance.id })).instances;
      showError(null);
    } catch (err) {
      showError(err);
    }
    render();
  });
  const actions = el("div", "", "actions");
  actions.append(test, button("Edit", "Edit " + instance.name, () => edit(instance.id)), remove);
  const r = el("div", "", "row");
  r.append(about, actions);
  return r;
}

function render() {
  const list = $("list");
  list.replaceChildren();
  for (const instance of instances) {
    const li = el("li");
    li.append(editing === instance.id ? form(instance) : row(instance));
    list.append(li);
  }
  if (editing === "") {
    const li = el("li");
    li.append(form(null));
    list.append(li);
  } else if (!instances.length) {
    list.append(el("li", "No instances yet. No download is held back until you add one.", "bad"));
  }
  $("add").hidden = editing !== null;
  const first = list.querySelector("form select");
  if (first) first.focus();
}

$("add").addEventListener("click", () => edit(""));

function heldRow(download) {
  const about = el("div", "", "about");
  about.append(el("strong", download.title));
  const r = el("div", "", "row");
  r.append(about);
  const li = el("li");
  li.append(r);
  const titles = (download.watching || []).filter(Boolean).join(", ") || "A title";
  const minutes = Math.ceil(download.seconds / 60);
  if (download.outcome !== "waiting") {
    about.append(el("small", download.outcome === "resumed"
      ? "Keeps downloading, because it was resumed by hand. It is held back again when playback of " + titles + " starts anew."
      : "Keeps downloading, because the download client did not pause it.", "warn"));
    return li;
  }
  about.append(el("small", download.playing ? titles + " is being watched."
    : titles + " was watched until recently. " + (minutes > 0 ? "Resumes in about " + minutes + " min." : "Resumes shortly.")));
  const resume = button("Resume now", "Resume " + download.title + " now", async () => {
    resume.disabled = true;
    resume.textContent = "Resuming…";
    try {
      showHeld((await call("api/held/resume", { id: download.id })).held);
    } catch (err) {
      about.querySelector(".bad")?.remove();
      about.append(el("small", err.message, "bad"));
      resume.disabled = false;
      resume.textContent = "Resume now";
    }
  });
  r.append(resume);
  return li;
}

let heldShown = "";
async function refreshHeld() {
  if (document.hidden) return;
  // A list asked for before a click would undo what the click just showed.
  const before = heldShown;
  try {
    const { held } = await call("api/held");
    if (heldShown === before) showHeld(held);
  } catch (err) {
    replaceHeld(err.message, [el("li", err.message, "bad")]);
  }
}

function showHeld(held) {
  replaceHeld(JSON.stringify(held.map((d) => ({ ...d, seconds: Math.ceil(d.seconds / 60) }))),
    held.length ? held.map(heldRow) : [el("li", "Nothing. No download would replace what is being watched.", "hint")]);
}

// Unchanged content stays, or screen readers would read it out every time.
function replaceHeld(content, rows) {
  if (content === heldShown) return;
  heldShown = content;
  $("held").replaceChildren(...rows);
}
refreshHeld();
setInterval(refreshHeld, 10000);
document.addEventListener("visibilitychange", refreshHeld);

(async () => {
  try {
    instances = (await call("api/instances")).instances;
    render();
  } catch (err) {
    $("list").replaceChildren();
    $("add").hidden = true;
    showError(err);
  }
})();
