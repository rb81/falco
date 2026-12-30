// Node test that draws the chat screen in jsdom from a fake event stream and
// checks the buttons under a finished reply: Copy, Read aloud and Try again
// appear on the closing reply of a turn, and only there. It also checks the
// microphone button: it shows while voice mode is on and a listening model is
// ready, and hides when voice mode is off or no listening model is ready,
// while read-aloud stays either way. It needs the jsdom package; without it
// the test prints "skipped" and passes. Point FALCO_JSDOM at a folder that has
// jsdom in its node_modules to run it.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (e) { console.log("skipped: jsdom is not installed"); process.exit(0); }

const dir = path.join(__dirname, "..", "static");
const html = fs.readFileSync(path.join(dir, "index.html"), "utf8");
const scripts = [...html.matchAll(/<script src="\/([^"]+)"><\/script>/g)].map((m) => m[1]).filter((f, i, all) => i <= all.indexOf("chat.js"));
const dom = new JSDOM('<!doctype html><body><div id="top"></div><div id="box"></div><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { url: "http://localhost/", runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of scripts) new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);

// app.js owns these; the chat screen only needs their shape.
new vm.Script("const Activity = { byChat: {}, listeners: new Set() }; function setTop(title, actions, state) { $('top').replaceChildren(state); } const Notes = { refresh() {} };", { filename: "stub" }).runInContext(ctx);

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = (ms) => new Promise((r) => setTimeout(r, ms || 60));

// The stream sends the given events once and then stays open, returning a
// push() helper to inject more events later.
let pushEvent = null;
function sse(events) {
  const enc = new w.TextEncoder();
  let sent = false;
  return { status: 200, ok: true, body: { getReader: () => ({ read: () => {
    if (!sent) { sent = true; return Promise.resolve({ value: enc.encode(events.map(([name, data]) => "event: " + name + "\ndata: " + JSON.stringify(data) + "\n\n").join("")), done: false }); }
    return new Promise((resolve) => {
      pushEvent = (name, data) => resolve({ value: enc.encode("event: " + name + "\ndata: " + JSON.stringify(data) + "\n\n"), done: false });
    });
  } }) } };
}

const imageID = "e".repeat(32);
const audioID = "f".repeat(32);
const unlistedID = "0".repeat(32);
const media = { artifacts: [{ id: imageID, kind: "image", mime: "image/png", size: 10 },
  { id: audioID, kind: "audio", mime: "audio/wav", size: 20 }] };
const messages = [
  { id: 1, kind: "user", content: "Hello", attachments: [
    { id: "a".repeat(32), name: "notes.pdf", kind: "pdf", pages: 1, provenance: "original" },
    { id: "b".repeat(32), name: "old.png", kind: "image", provenance: "processed" },
    { id: "c".repeat(32), name: "old.pdf", kind: "pdf", provenance: "unavailable", text_available: false },
  ] },
  { id: 2, kind: "assistant", content: "Let me check." },
  { id: 3, kind: "call", content: "{}" },
  { id: 4, kind: "tool", content: "{}" },
  { id: 5, kind: "assistant", content: `All done.\n\n![Picture](artifact:${imageID})\n\n![Voice note](artifact:${audioID})\n\n![Unlisted](artifact:${unlistedID})` },
  { id: 6, kind: "user", content: "[Timer 1] Scheduled message sent. See [Timers](#/timers)." },
  { id: 7, kind: "user", content: "[Timer 2] Scheduled message held for approval. See [Review](#/review) and [Timers](#/timers)." },
  { id: 8, kind: "user", content: "[Timer 3] Scheduled message failed. See [Timers](#/timers) before creating another schedule." },
  { id: 9, kind: "user", content: "[Timer 4] Scheduled message missed its time and was not sent. See [Timers](#/timers)." },
  { id: 10, kind: "user", content: "[Timer 5] Delivery is uncertain. Check the destination before any new send; see [Timers](#/timers)." },
  { id: 11, kind: "user", content: "[bad](#/settings) [bad](#/timers?x=1) [bad](#/timers/1) [bad](#/%74imers) [bad](javascript:alert) [web](https://example.org/)" },
];
w.fetch = async () => sse([["title", "Reviewed reminder"], ["messages", messages], ["status", { state: "idle", outcome: "done" }]]);
w.api = async (method, p) => {
  if (p === "/api/voice") return { ok: true, status: 200, data: { available: true, prefs: { enabled: true, stt_plugin: "s1" },
    plugins: [{ id: "s1", kind: "stt", status: { state: "ready" }, module_ok: true }] } };
  return { ok: true, status: 200, data: p.includes("/artifacts") ? media : {} };
};

(async () => {
  const root = w.document.getElementById("box");
  const stop = await w.chatView(root, "c1");
  await tick(200);
  check(root.querySelector("h1").textContent === "Reviewed reminder", "a directly opened chat uses its own title, not the sidebar");
  check(!root.textContent.includes("Automated Back Office message") && !root.textContent.includes("Open working chat"),
    "the transcript shows no automated message banner or origin link");
  const replies = [...root.querySelectorAll(".msg-assistant:not(.live)")];
  const chips = [...root.querySelectorAll(".file-chip")];
  check(chips.length === 3, "attachment chips appear");
  check(chips[0].querySelector('a[href$="/content?view=1"]') && chips[0].querySelector('a[download]'), "PDF original has view and download controls");
  check(chips[0].querySelector("button[aria-label='Save to Library']"), "sent original chip has a Save to Library control");
  check(chips[1].textContent.includes("Processed image; original not retained") && chips[1].querySelector('a[href$="?download=1"]').textContent.includes("processed image"), "historical image labels its processed download");
  check(!chips[1].querySelector("button[aria-label='Save to Library']") && !chips[2].querySelector("button[aria-label='Save to Library']"), "chips without a retained original have no Save to Library control");
  check(chips[2].textContent.includes("Original not retained") && !chips[2].querySelector("a"), "historical PDF explains missing original");
  check(chips[2].textContent.includes("Extracted text unavailable"), "missing PDF text is reported separately");
  check(replies.length === 2, "both replies are drawn, got " + replies.length);
  check(!replies[0].querySelector(".actions"), "a reply before a tool step has no buttons");
  const labels = [...replies[1].querySelectorAll(".actions button")].map((b) => b.getAttribute("aria-label"));
  check(labels.join("|") === "Copy|Read aloud|Try again", "closing reply buttons: " + labels.join("|"));
  check(replies[1].querySelector(`img[src="/api/artifacts/${imageID}"]`) &&
    replies[1].querySelector(`audio[src="/api/artifacts/${audioID}"]`), "listed image and audio markers render as media");
  check(!replies[1].querySelector(`[src="/api/artifacts/${unlistedID}"]`) &&
    replies[1].textContent.includes(unlistedID), "an unlisted artifact marker remains text");
  for (const [id, state] of [[6, "sent"], [7, "held"], [8, "failed"], [9, "missed"], [10, "uncertain"]]) {
    const notice = root.querySelector('.msg-user[data-id="' + id + '"]');
    const links = [...notice.querySelectorAll("a")];
    check(links.map((a) => a.getAttribute("href")).join("|") === (state === "held" ? "#/review|#/timers" : "#/timers"), state + " notice links");
    for (const link of links) {
      check(!link.hasAttribute("target") && link.tabIndex === 0, state + " link stays in the app and is keyboard reachable");
      link.focus();
      check(w.document.activeElement === link, state + " link receives focus");
    }
  }
  const unsafe = root.querySelector('.msg-user[data-id="11"]');
  check(unsafe.querySelectorAll("a").length === 1 && unsafe.querySelector("a").getAttribute("href") === "https://example.org/" &&
    unsafe.querySelector("a").getAttribute("target") === "_blank" && unsafe.querySelector("a").getAttribute("rel") === "noopener noreferrer",
    "arbitrary hash and script URLs stay text; external links keep their protections");
  root.querySelector('.msg-user[data-id="7"] a[href="#/review"]').click();
  await tick();
  check(w.location.hash === "#/review", "internal link navigates in the current page");
  // The "Latest" button lives inside .dock so it floats above tall composers and notices.
  check(root.querySelector(".dock .jump") !== null, "Latest button is anchored inside .dock");
  // Triggering a redraw with no message changes must keep the existing DOM nodes
  // intact (the keyed renderer must not recreate assistant or attachment nodes).
  const firstReplyEl = replies[0];
  const userWithFilesEl = root.querySelector(".msg-user");
  pushEvent("status", { state: "running", outcome: "" });
  await tick(100);
  const busy = w.document.querySelector('#top [role="img"][aria-label="Working"]');
  check(busy && !busy.textContent && busy.querySelectorAll(".dot").length === 3, "the compact Working indicator has an accessible label");
  check(root.querySelector(".msg-assistant:not(.live)") === firstReplyEl, "assistant message node is preserved across redraws");
  check(root.querySelector(".msg-user") === userWithFilesEl, "user attachment message node is preserved across redraws");
  const draft = root.querySelector(".composer-input");
  draft.value = "Keep this draft";
  const continuationCalls = [];
  const api = w.api;
  w.api = async (method, p, body) => {
    if (method === "POST") continuationCalls.push([method, p, body]);
    return api(method, p, body);
  };
  pushEvent("status", { state: "idle", outcome: "limit_reached" });
  await tick(100);
  const resume = [...root.querySelectorAll(".notice button")].find((b) => b.textContent === "Continue");
  check(resume, "a persisted run limit offers Continue even without live error text");
  resume.click();
  await tick();
  check(continuationCalls.some(([, p, body]) => p === "/api/conversations/c1/continue" && !body) &&
    !continuationCalls.some(([, p]) => p.endsWith("/messages")), "Continue uses the dedicated action, not the composer");
  check(draft.value === "Keep this draft", "Continue does not consume the composer draft");
  // The microphone button shows while voice mode is on and a listening model
  // is ready, and hides when Settings, Voice turns it off or no listening
  // model is ready; read-aloud stays either way.
  const mic0 = root.querySelector(".voice-toggle");
  check(mic0 && !mic0.hidden, "microphone shows while voice mode is on and a listening model is ready");
  w.api = async (method, p) => {
    if (p === "/api/voice") return { ok: true, status: 200, data: { available: true, prefs: { enabled: false }, plugins: [] } };
    return { ok: true, status: 200, data: p.includes("/artifacts") ? media : {} };
  };
  const root2 = w.document.createElement("div");
  w.document.body.append(root2);
  const stop2 = await w.chatView(root2, "c1");
  await tick(200);
  const mic = root2.querySelector(".voice-toggle");
  check(mic && mic.hidden === true, "microphone hides when voice mode is off");
  check([...root2.querySelectorAll(".msg-assistant .actions button")].some((b) => b.getAttribute("aria-label") === "Read aloud"), "read-aloud stays when voice mode is off");
  if (typeof stop2 === "function") stop2();
  root2.remove();
  // Voice mode on but no listening model ready: the button stays hidden
  // rather than leading to a refusal.
  w.api = async (method, p) => {
    if (p === "/api/voice") return { ok: true, status: 200, data: { available: true, prefs: { enabled: true, stt_plugin: "s1" },
      plugins: [{ id: "s1", kind: "stt", status: { state: "none" }, module_ok: true }] } };
    return { ok: true, status: 200, data: p.includes("/artifacts") ? media : {} };
  };
  const root3 = w.document.createElement("div");
  w.document.body.append(root3);
  const stop3 = await w.chatView(root3, "c1");
  await tick(200);
  const mic3 = root3.querySelector(".voice-toggle");
  check(mic3 && mic3.hidden === true, "microphone hides while no listening model is ready");
  check([...root3.querySelectorAll(".msg-assistant .actions button")].some((b) => b.getAttribute("aria-label") === "Read aloud"), "read-aloud stays while no listening model is ready");
  if (typeof stop3 === "function") stop3();
  root3.remove();
  if (typeof stop === "function") stop();
  console.log("chat.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error("FAIL:", e && e.stack || e); process.exit(1); });
