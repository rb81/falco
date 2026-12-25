// Node test for the parent side of the sandboxed voice frame: when the frame
// navigates to another document, the parent must destroy it, fail every
// waiting call and ignore its messages, so navigated content cannot inherit
// the frame's trusted identity or keep receiving pushed microphone audio. No
// browser needed. Run by voice_node_test.go; it needs only Node, no packages.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const dir = path.join(__dirname, "..", "static");
const posted = []; // messages the parent pushed into the frame
const winListeners = {};

function makeElement() {
  const listeners = {};
  return {
    attrs: {},
    removed: false,
    contentWindow: { postMessage: (m) => posted.push(m) },
    setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener(n, f) { listeners[n] = f; },
    removeEventListener(n, f) { if (listeners[n] === f) delete listeners[n]; },
    remove() { this.removed = true; },
    fire(n) { if (listeners[n]) listeners[n](); },
  };
}

const created = [];
const sandbox = {
  window: {
    addEventListener: (n, f) => { winListeners[n] = f; },
    removeEventListener: (n, f) => { if (winListeners[n] === f) delete winListeners[n]; },
  },
  document: {
    createElement: () => { const el = makeElement(); created.push(el); return el; },
    body: { append: () => {} },
  },
  console, setTimeout, clearTimeout,
};
vm.createContext(sandbox);
// const declarations are not globals of the context, so read them back out.
const load = (f, name) => vm.runInContext(fs.readFileSync(path.join(dir, f), "utf8") + "\n;" + name, sandbox, { filename: f });
sandbox.VoiceProtocol = load("voice-protocol.js", "VoiceProtocol");
const [voiceFrame, voiceFrames] = load("voice-client.js", "[voiceFrame, voiceFrames]");

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = () => new Promise((r) => setTimeout(r, 5));

(async () => {
  const api = voiceFrame("p", "tts");
  const el = created[0];
  check(el && el.attrs.sandbox === "allow-scripts", "frame is sandboxed without same-origin");
  check(typeof winListeners.message === "function", "parent listens for frame messages");

  // The first load is the host page itself; the frame must stay alive.
  el.fire("load");
  winListeners.message({ data: { type: "hello" }, source: el.contentWindow, origin: "null" });
  await tick();

  // A job in flight: the parent pushes the request into the frame.
  let settled = null;
  api.speak("hi", "", 1, () => {}).then((v) => { settled = "ok:" + v; }, (e) => { settled = "fail:" + e.message; });
  await tick();
  check(posted.some((m) => m.type === "speak"), "speak request pushed into the frame");
  check(settled === null, "job waits for the frame");

  // The frame navigates to another document: a second load event.
  el.fire("load");
  await tick();
  check(settled !== null && settled.startsWith("fail:"), "waiting call fails on navigation, got " + settled);
  check(el.removed, "navigated frame is removed");
  check(winListeners.message === undefined, "message listener is removed");
  check(!voiceFrames.has("p"), "navigated frame leaves the cache");

  // The navigated document can no longer reach the parent, and the dead
  // frame refuses new work instead of pushing audio into it.
  let refused = null;
  try { await api.speak("again", "", 1, () => {}); } catch (e) { refused = e.message; }
  check(refused !== null, "calls on the destroyed frame are refused");
  check(posted.filter((m) => m.type === "speak").length === 1, "nothing more is pushed into the navigated frame");

  // A fresh frame for the same plugin still works after the destruction.
  const again = voiceFrame("p", "tts");
  check(again !== api && created.length === 2, "a fresh frame can be created afterwards");
  console.log("ok " + n + " checks");
  process.exit(0);
})().catch((e) => { console.error("FAIL: " + e.message); process.exit(1); });
