// Node test that renders the Voice settings tab in jsdom with sample data in
// every download state (not downloaded, queued, downloading, partial, ready,
// failed), checks the cards, status areas and actions, opens the approval
// dialog and checks the host chips, and renders the empty states. It needs the
// jsdom package; without it the test prints "skipped" and passes. Point
// FALCO_JSDOM at a folder that has jsdom in its node_modules to run it.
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
const dom = new JSDOM('<!doctype html><body><div id="box"></div><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "voice-protocol.js", "voice-client.js", "voice-speaker.js", "voice-bench.js", "settings-voice-model.js", "settings-voice-remote.js", "settings-voice.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = () => new Promise((r) => setTimeout(r, 20));

const MB = 1 << 20;
const src = [{ id: "model", base_url: "https://models.example.com/r/", override: "", host: "models.example.com", licence: "Apache-2.0", version: "1" }];
const plugin = (id, kind, status) => ({ id, name: "Model " + id, purpose: "Purpose of " + id + ".", kind, runtime: "browser", version: "1.0.0",
  voices: kind === "tts" ? [{ id: "v1", label: "Voice one", language: "en-US" }] : [], requirements: { min_memory_mb: 1024, webgpu: "none" }, sources: src, module_ok: true,
  status: Object.assign({ state: "none", done: 0, total: 100 * MB, files: 2, files_done: 0 }, status) });
const sample = (plugins) => ({ available: true, prefs: { tts_plugin: "t-ready", tts_voice: "v1", stt_plugin: "s-none", speed: 1, overrides: {} }, plugins });
const states = sample([
  plugin("s-none", "stt", {}),
  plugin("s-queued", "stt", { state: "queued", position: 2 }),
  plugin("s-part", "stt", { state: "partial", done: 30 * MB, files_done: 1 }),
  plugin("t-down", "tts", { state: "downloading", done: 50 * MB, speed: 2 * MB, file: "model.onnx" }),
  plugin("t-ready", "tts", { state: "ready", done: 100 * MB, files_done: 2 }),
  plugin("t-fail", "tts", { state: "error", error: "model.onnx: the server answered 404" }),
]);

let data = states;
const calls = [];
w.api = async (method, p, body) => {
  calls.push(method + " " + p + (body ? " " + JSON.stringify(body) : ""));
  if (method === "GET" && p === "/api/voice") return { ok: true, status: 200, data };
  return { ok: true, status: 200, data: {} };
};
const text = (el) => el.textContent.replace(/\s+/g, " ");

(async () => {
  const box = w.document.getElementById("box");
  await w.voiceTab(box);
  const cards = [...box.querySelectorAll(".record")];
  check(cards.length === 6, "one card per model");
  check(box.querySelector("table") === null, "no table");
  const by = (id) => cards.find((c) => text(c).includes("Model " + id));
  const btns = (c) => [...c.querySelectorAll("button")].map((b) => b.textContent);
  check(/Not downloaded/.test(text(by("s-none"))) && btns(by("s-none")).some((t) => t.startsWith("Download (100 MB)")), "not downloaded has a download action");
  check(/Queued, position 2/.test(text(by("s-queued"))) && btns(by("s-queued")).includes("Remove from queue"), "queued shows position and removal");
  check(/Partly downloaded/.test(text(by("s-part"))) && by("s-part").querySelector("progress"), "partial shows kept bytes");
  const down = by("t-down");
  const bar = down.querySelector("progress");
  check(bar && bar.getAttribute("max") === String(100 * MB) && bar.getAttribute("value") === String(50 * MB), "downloading has a real progress bar");
  check(/50%/.test(text(down)) && /50 MB of 100 MB/.test(text(down)) && /2 MB\/s/.test(text(down)) && /model\.onnx/.test(text(down)) && btns(down).includes("Cancel download"), "downloading shows percent, bytes, speed, file, cancel");
  check(/Ready/.test(text(by("t-ready"))) && btns(by("t-ready")).includes("Delete files"), "ready can be deleted");
  const fail = by("t-fail");
  check(/Failed/.test(text(fail)) && /404/.test(text(fail)) && fail.querySelector(".notice.bad") && btns(fail).includes("Retry"), "failed shows the reason and Retry");
  check(/Apache-2\.0/.test(text(by("s-none"))) && /100 MB/.test(text(by("s-none"))), "pills and facts line");

  // The tab reads top to bottom in four ordered sections, and each kind's
  // model cards sit in the slot under their own choice card.
  const heads = [...box.querySelectorAll(".section-head h2")].map((h) => h.textContent);
  check(heads.join("|") === "Voice mode|Speech recognition|Text to speech|Online voices", "the sections read in order: " + heads.join("|"));
  const secOf = (title) => {
    const h = [...box.querySelectorAll(".section-head h2")].find((x) => x.textContent === title);
    return h ? h.closest("section.section") : null;
  };
  check(secOf("Speech recognition") && /Model s-none/.test(text(secOf("Speech recognition"))) && !/Model t-ready/.test(text(secOf("Speech recognition"))), "speech models sit under Speech recognition");
  check(secOf("Text to speech") && /Model t-ready/.test(text(secOf("Text to speech"))) && !/Model s-none/.test(text(secOf("Text to speech"))), "voice models sit under Text to speech");

  // The choices card offers a preview for the ready voice and queues the chosen models.
  const all = [...box.querySelectorAll("button")];
  const tryBtn = all.find((b) => b.textContent === "Try this voice");
  check(tryBtn && !tryBtn.disabled, "preview enabled for a ready voice");
  const rec = all.find((b) => b.textContent.startsWith("Download recommended"));
  check(rec && !rec.disabled, "download recommended offers the missing chosen models");

  // The approval dialog shows the host chips and sends the request.
  [...by("s-none").querySelectorAll("button")].find((b) => b.textContent.startsWith("Download (")).click();
  await tick();
  const dlg = w.document.querySelector("dialog");
  check(dlg && dlg.querySelector(".host-chip") && dlg.querySelector(".host-chip").textContent === "models.example.com", "dialog lists the hosts to approve");
  check(dlg.querySelector("fieldset.group input[type=url]"), "dialog groups the source override fields");
  [...dlg.querySelectorAll("button")].find((b) => b.textContent.startsWith("Approve and download")).click();
  await tick();
  await tick();
  check(calls.some((c) => c.startsWith("POST /api/voice/plugins/s-none/download") && c.includes("models.example.com")), "approving sends the download with the hosts");
  check(w.document.querySelector("dialog") === null, "dialog closes");

  // The reply depth is offered and saved with the other choices.
  data = sample([plugin("only-stt", "stt", {})]);
  const dep = w.document.createElement("div");
  await w.voiceTab(dep);
  check(/Reply depth/.test(text(dep)), "reply depth is offered");
  calls.length = 0;
  dep.querySelector("form.voice-choices").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await tick();
  check(calls.some((c) => c.startsWith("PUT /api/voice ") && c.includes('"reply_depth":"deep"')), "saving sends the reply depth");
  // Empty states.
  data = sample([]);
  const empty = w.document.createElement("div");
  await w.voiceTab(empty);
  check(/No voice models yet/.test(text(empty)) && [...empty.querySelectorAll("button")].some((b) => b.textContent === "Check again"), "empty state offers an action");
  data = sample([plugin("only-stt", "stt", {})]);
  const half = w.document.createElement("div");
  await w.voiceTab(half);
  check(/No text to speech models/.test(text(half)), "a kind without models says so");
  // An online voice shows what is sent, a write-only key field and the agreement; it has no download.
  const online = Object.assign(plugin("t-net", "tts", { state: "setup", total: 0 }), { runtime: "remote", sources: [], requirements: {},
    remote: { instance_id: "i", hosts: ["api.example.com"], sends: "The sentences to speak.", not_sent: "Chat, files and keys.", sample_rate: 24000, tags: ["[laughs]"], consent: false,
      fields: [{ name: "api_key", label: "API key", type: "string", secret: true, configured: true }, { name: "model", label: "Model", type: "enum", options: ["m1"], value: "m1" }] } });
  data = sample([online]);
  const net = w.document.createElement("div");
  await w.voiceTab(net);
  const nc = net.querySelector(".record");
  check(!nc.closest("form.voice-choices"), "the online voice card's form does not nest inside the choices form");
  check(/Needs setup/.test(text(nc)) && /api\.example\.com/.test(text(nc)) && /The sentences to speak/.test(text(nc)) && /Chat, files and keys/.test(text(nc)), "online voice states what is sent and what is not");
  check(!/Download/.test(text(nc)) && nc.querySelector("input[type=password]").value === "" && nc.querySelector("input[type=checkbox]"), "online voice has no download, an empty key box and an agreement box");
  calls.length = 0;
  nc.querySelector("input[type=checkbox]").checked = true;
  // The remote card's form wraps the card (form in the body, Save in the foot).
  nc.closest("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await tick();
  check(calls.some((c) => c.startsWith("PUT /api/voice/plugins/t-net/remote") && c.includes('"consent":true')), "saving sends the agreement");
  // A ready online voice with account voices loads them into the voice list and searches on Enter.
  online.status = { state: "ready", total: 0 };
  online.remote.account_voices = true;
  online.remote.consent = true;
  data = Object.assign(sample([online]), { prefs: { tts_plugin: "t-net", tts_voice: "v1", stt_plugin: "", speed: 1, overrides: {} } });
  const getApi = w.api;
  const asked = [];
  w.api = async (method, p, body) => {
    if (p.startsWith("/api/voice/plugins/t-net/voices")) { asked.push(p); return { ok: true, status: 200, data: { voices: [{ id: "Abc123xyz9", label: "Maya (UK)", language: "en" }] } }; }
    return getApi(method, p, body);
  };
  const acct = w.document.createElement("div");
  await w.voiceTab(acct);
  await tick();
  check(asked.length === 1 && /search=$/.test(asked[0]), "account voices load when the online voice is chosen");
  const box2 = [...acct.querySelectorAll("input[type=search]")][0];
  check(box2 && !box2.closest(".field").hidden, "the voice search box is shown");
  box2.value = "may";
  box2.dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  await tick();
  check(asked.length === 2 && /search=may$/.test(asked[1]), "Enter searches the account voices");
  acct.querySelector("button[aria-label=Voice]").click();
  check(/Maya \(UK\)/.test(text(acct.querySelector(".voice-choices"))), "listed voices are offered");

  // Polling a local download updates that local card without replacing a remote
  // voice card (so typing a key or consent choice is never wiped out).
  const localDown = plugin("s-dl", "stt", { state: "downloading", done: 10 * MB, speed: 1 * MB, file: "a.bin" });
  const remoteCardData = Object.assign(plugin("t-rem", "tts", { state: "setup", total: 0 }), {
    runtime: "remote", sources: [], requirements: {},
    remote: { instance_id: "r1", hosts: ["api.example.com"], sends: "Text.", not_sent: "Chat.", sample_rate: 24000, tags: [], consent: false,
      fields: [{ name: "api_key", label: "API key", type: "string", secret: true, configured: false }] },
  });
  let pollData = sample([localDown, remoteCardData]);
  w.api = async (method, p) => (method === "GET" && p === "/api/voice" ? { ok: true, status: 200, data: pollData } : { ok: true, status: 200, data: {} });
  const pollBox = w.document.createElement("div");
  w.document.body.append(pollBox);
  const stopPoll = await w.voiceTab(pollBox);
  const keyInput = pollBox.querySelector("input[type=password]");
  keyInput.value = "sk-typing";
  // Advance the local download by rewriting pollData and wait for one poll tick.
  pollData = sample([Object.assign({}, localDown, { status: { state: "downloading", done: 60 * MB, total: 100 * MB, speed: 5 * MB, file: "b.bin" } }), remoteCardData]);
  await new Promise((r) => setTimeout(r, 1650));
  check(pollBox.querySelector("input[type=password]") === keyInput && keyInput.value === "sk-typing", "remote voice key input survives local download polling");
  check(/60%/.test(text(pollBox)), "local downloading card updates in place");
  if (typeof stopPoll === "function") stopPoll();
  pollBox.remove();

  console.log("ok " + n + " checks");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
