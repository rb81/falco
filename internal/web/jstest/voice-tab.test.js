// Node test that renders the Voice settings tab in jsdom with sample data in
// every download state (not downloaded, queued, downloading, partial, ready,
// failed, online), checks the Voice settings card (switch, model choices,
// status lines, save bar), the Models & services table and its in-place
// polling, the switch's own save, the empty state and the account-voice
// search. It needs the jsdom package; without it the test prints "skipped" and
// passes. Point FALCO_JSDOM at a folder that has jsdom in its node_modules to
// run it.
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
const dom = new JSDOM('<!doctype html><body><div id="box"></div><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { url: "http://localhost/", runScripts: "outside-only", pretendToBeVisual: true });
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
const sample = (plugins, prefs) => ({ available: true, prefs: Object.assign({ tts_plugin: "t-ready", tts_voice: "v1", stt_plugin: "s-none", speed: 1, overrides: {}, enabled: true, reply_depth: "deep" }, prefs), plugins });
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
  if (method === "PUT" && p === "/api/voice") { data = Object.assign({}, data, { prefs: Object.assign({}, data.prefs, body) }); return { ok: true, status: 200, data }; }
  return { ok: true, status: 200, data: {} };
};
const text = (el) => el.textContent.replace(/\s+/g, " ");
const toasts = () => [...w.document.querySelectorAll(".toast")].map((t) => text(t));

(async () => {
  const box = w.document.getElementById("box");
  await w.voiceTab(box);
  await tick();

  // The Models & services table lists one row per model with its state.
  const table = box.querySelector("table");
  check(table !== null, "models are a table");
  const rows = [...table.querySelectorAll("tbody tr")];
  check(rows.length === 6, "one row per model");
  const rowOf = (id) => rows.find((r) => text(r).includes("Model " + id));
  check(/Listening/.test(text(rowOf("s-none"))) && /Not downloaded/.test(text(rowOf("s-none"))) && /100 MB/.test(text(rowOf("s-none"))) && /This device/.test(text(rowOf("s-none"))), "not downloaded row: type, state, size, source");
  check(/Queued, position 2/.test(text(rowOf("s-queued"))), "queued row shows its position");
  check(/Partly downloaded/.test(text(rowOf("s-part"))), "partial row shows kept bytes state");
  check(/Downloading 50%/.test(text(rowOf("t-down"))), "downloading row shows live percent");
  check(/Ready/.test(text(rowOf("t-ready"))), "ready row shows ready");
  check(/Failed/.test(text(rowOf("t-fail"))), "failed row shows failed");
  check(/Speaking/.test(text(rowOf("t-ready"))), "type column says speaking for a tts model");

  // A row opens the model's own page.
  rowOf("s-none").dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  check(w.location.hash === "#/settings/voice/s-none", "row click opens the model page, got " + w.location.hash);
  w.location.hash = "";

  // The Voice settings card: switch, choices, status lines, save bar.
  const form = box.querySelector('form[aria-label="Voice settings"]');
  check(form !== null, "one voice settings form");
  const sw = form.querySelector('button[role="switch"]');
  check(sw && sw.getAttribute("aria-checked") === "true" && /On/.test(text(sw)), "voice mode switch shows the saved on state");
  check(/Voice mode/.test(text(form)) && /Listening model/.test(text(form)) && /Speaking model/.test(text(form)) && /Reply depth/.test(text(form)), "card offers mode, listening, speaking and reply depth");
  const save = [...form.querySelectorAll("button")].find((b) => b.textContent === "Save changes");
  check(save && save.hidden === true, "Save changes hides while nothing changed");
  const tryBtn = [...form.querySelectorAll("button")].find((b) => b.textContent === "Try voice");
  const benchBtn = [...form.querySelectorAll("button")].find((b) => b.textContent === "Speed test");
  check(tryBtn && !tryBtn.disabled, "Try voice enabled for a ready speaking model");
  check(benchBtn && !benchBtn.disabled, "Speed test enabled for a ready model");
  // The status line under the listening select names the state and links to the page.
  const sttLine = [...form.querySelectorAll(".status-line")].map((x) => text(x)).join(" | ");
  check(/Not downloaded/.test(sttLine) && /Open model page/.test(sttLine), "listening status line shows state and page link");
  check(form.querySelector('a[href="#/settings/voice/s-none"]') !== null, "status line links to the chosen model's page");

  // Changing a choice shows Save changes; submitting saves every choice.
  const speed = form.querySelector('input[type="number"]');
  speed.value = "1.5";
  speed.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(save.hidden === false, "Save changes appears once a choice differs");
  calls.length = 0;
  form.dispatchEvent(new w.Event("submit", { cancelable: true }));
  await tick();
  const put = calls.find((c) => c.startsWith("PUT /api/voice "));
  check(put && put.includes('"speed":1.5') && put.includes('"enabled":true') && put.includes('"stt_plugin":"s-none"') && put.includes('"reply_depth":"deep"'), "saving sends every choice: " + put);
  await tick();
  check(save.hidden === true, "Save changes hides again after saving");

  // Submitting a clean form changes nothing.
  calls.length = 0;
  form.dispatchEvent(new w.Event("submit", { cancelable: true }));
  await tick();
  check(!calls.some((c) => c.startsWith("PUT /api/voice")), "clean form sends nothing");
  check(toasts().some((t) => /Nothing changed/.test(t)), "clean form says nothing changed");

  // The voice mode switch saves on its own, sending only the switch change.
  calls.length = 0;
  sw.click();
  await tick();
  await tick();
  const swPut = calls.find((c) => c.startsWith("PUT /api/voice "));
  check(swPut && swPut.includes('"enabled":false') && swPut.includes('"stt_plugin":"s-none"'), "switch saves at once with the saved choices: " + swPut);
  check(sw.getAttribute("aria-checked") === "false" && /Off/.test(text(sw)), "switch shows the new off state");
  check(toasts().some((t) => /Voice mode off/.test(t)), "switch explains what off means");

  // Empty state: no models at all still renders the card and points to Plugins.
  data = sample([]);
  const empty = w.document.createElement("div");
  await w.voiceTab(empty);
  check(/No voice models yet/.test(text(empty)), "empty state names the gap");
  const plug = empty.querySelector('a[href="#/settings/plugins"]');
  check(plug && /Open Plugins/.test(text(plug)), "empty state links to Plugins");
  check(empty.querySelector('form[aria-label="Voice settings"]') !== null, "card still renders without models");

  // An online voice is a row like any other, with its own state words.
  const online = Object.assign(plugin("t-net", "tts", { state: "setup", total: 0 }), { runtime: "remote", sources: [], requirements: {},
    remote: { instance_id: "i", hosts: ["api.example.com"], sends: "The sentences to speak.", not_sent: "Chat, files and keys.", sample_rate: 24000, tags: ["[laughs]"], consent: false,
      fields: [{ name: "api_key", label: "API key", type: "string", secret: true, configured: true }, { name: "model", label: "Model", type: "enum", options: ["m1"], value: "m1" }] } });
  data = sample([online]);
  const net = w.document.createElement("div");
  await w.voiceTab(net);
  const netRow = net.querySelector("tbody tr");
  check(/Needs setup/.test(text(netRow)) && /Online/.test(text(netRow)), "online row shows needs setup and online source");
  check(!/Download/.test(text(netRow)), "online row offers no download size");
  netRow.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  check(w.location.hash === "#/settings/voice/t-net", "online row opens its own page");
  w.location.hash = "";

  // A ready online voice with account voices loads them into the voice list
  // and searches on Enter.
  online.status = { state: "ready", total: 0 };
  online.remote.account_voices = true;
  online.remote.consent = true;
  data = sample([online], { tts_plugin: "t-net", tts_voice: "v1", stt_plugin: "" });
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
  check(/1 voice match/.test(text(acct)), "the result count is reported");
  acct.querySelector("button[aria-label=Voice]").click();
  check(/Maya \(UK\)/.test(text(acct.querySelector('form[aria-label="Voice settings"]'))), "listed voices are offered");
  w.api = getApi;

  // Polling a local download updates the table in place without rebuilding the
  // card, so an unsaved choice survives the poll.
  const localDown = plugin("s-dl", "stt", { state: "downloading", done: 10 * MB, speed: 1 * MB, file: "a.bin" });
  let pollData = sample([localDown]);
  w.api = async (method, p, body) => {
    if (method === "GET" && p === "/api/voice") return { ok: true, status: 200, data: pollData };
    if (method === "PUT" && p === "/api/voice") { pollData = Object.assign({}, pollData, { prefs: Object.assign({}, pollData.prefs, body) }); return { ok: true, status: 200, data: pollData }; }
    return { ok: true, status: 200, data: {} };
  };
  const pollBox = w.document.createElement("div");
  w.document.body.append(pollBox);
  const stopPoll = await w.voiceTab(pollBox);
  const speedInput = pollBox.querySelector('input[type="number"]');
  speedInput.value = "1.5";
  speedInput.dispatchEvent(new w.Event("input", { bubbles: true }));
  pollData = sample([Object.assign({}, localDown, { status: { state: "downloading", done: 60 * MB, total: 100 * MB, speed: 5 * MB, file: "b.bin" } })]);
  await new Promise((r) => setTimeout(r, 1650));
  check(/Downloading 60%/.test(text(pollBox.querySelector("table"))), "table updates in place while downloading");
  check(pollBox.querySelector('input[type="number"]') === speedInput && speedInput.value === "1.5", "unsaved choice survives polling");
  if (typeof stopPoll === "function") stopPoll();
  pollBox.remove();

  // A multi-engine plugin: the engine picker appears under the model select
  // with human labels and tradeoff lines, and saves at once when picked.
  const eng = (id, label, detail, voices) => ({ id, label, detail, version: "1.0.0", voices,
    requirements: { min_memory_mb: 1024, webgpu: "none" }, sources: src, module_ok: true,
    status: { state: "ready", done: 100 * MB, total: 100 * MB, files: 2, files_done: 2 } });
  const ea = eng("a", "Alpha", "Best sound", [{ id: "v-a", label: "Voice a", language: "en-US" }]);
  const eb = eng("b", "Beta", "Quick start", [{ id: "v-b", label: "Voice b", language: "en-US" }]);
  const multiPlugin = { id: "t-multi", name: "Model t-multi", purpose: "Purpose of t-multi.", kind: "tts", runtime: "browser",
    version: ea.version, voices: ea.voices, requirements: ea.requirements, sources: src, module_ok: true,
    status: ea.status, engine: "a", engines: [ea, eb] };
  data = sample([multiPlugin, plugin("s-flat", "stt", { state: "ready", done: 100 * MB, files_done: 2 })],
    { tts_plugin: "t-multi", tts_voice: "v-a", stt_plugin: "s-flat" });
  // A standalone mock: the polling section above replaced w.api and did not
  // restore it.
  w.api = async (method, p, body) => {
    calls.push(method + " " + p + (body ? " " + JSON.stringify(body) : ""));
    if (method === "GET" && p === "/api/voice") return { ok: true, status: 200, data };
    if (method === "PUT" && p === "/api/voice") { data = Object.assign({}, data, { prefs: Object.assign({}, data.prefs, body) }); return { ok: true, status: 200, data }; }
    if (method === "PUT" && p === "/api/voice/plugins/t-multi/engine") {
      const pl = data.plugins[0];
      const e = pl.engines.find((x) => x.id === body.engine);
      pl.engine = e.id;
      Object.assign(pl, { version: e.version, voices: e.voices, requirements: e.requirements, sources: e.sources, status: e.status });
      // The server clears a saved voice the new engine does not offer.
      data = sample(data.plugins, { tts_plugin: "t-multi", tts_voice: "", stt_plugin: "s-flat" });
      return { ok: true, status: 200, data };
    }
    return { ok: true, status: 200, data: {} };
  };
  const mbox = w.document.createElement("div");
  await w.voiceTab(mbox);
  await tick();
  const mform = mbox.querySelector('form[aria-label="Voice settings"]');
  const engBtn = mform.querySelector('button[aria-label="Speaking engine"]');
  check(engBtn !== null && !engBtn.closest(".field").hidden, "the engine picker shows for a multi-engine plugin");
  check(/Alpha/.test(text(engBtn)), "the picker shows the selected engine's label");
  const sttEngBtn = mform.querySelector('button[aria-label="Listening engine"]');
  check(sttEngBtn !== null && sttEngBtn.closest(".field").hidden, "a flat plugin shows no engine picker");
  const mLines = [...mform.querySelectorAll(".status-line")].map((x) => text(x)).join(" | ");
  check(/Alpha/.test(mLines), "the status line names the selected engine");
  check(/Alpha/.test(text(mbox.querySelector("tbody tr"))), "the models table names the selected engine");
  engBtn.click();
  const optsM = [...mform.querySelectorAll('[role="option"]')];
  check(optsM.length === 2 && /Alpha/.test(text(optsM[0])) && /Best sound/.test(text(optsM[0])) && /Beta/.test(text(optsM[1])) && /Quick start/.test(text(optsM[1])),
    "engine options show the label and the tradeoff line");
  calls.length = 0;
  optsM[1].dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  await tick();
  await tick();
  const engPut = calls.find((c) => c.startsWith("PUT /api/voice/plugins/t-multi/engine"));
  check(engPut && engPut.includes('"engine":"b"'), "picking an engine saves it at once: " + engPut);
  check(/Voice b/.test(text(mform.querySelector('button[aria-label="Voice"]'))), "the voice list follows the new engine");
  check(/Beta/.test(text(engBtn)), "the picker shows the new engine");
  check(toasts().some((t) => /Engine saved/.test(t)), "the engine save is confirmed");
  const mSave = [...mform.querySelectorAll("button")].find((b) => b.textContent === "Save changes");
  check(mSave && mSave.hidden === false, "Save changes offers to save the new engine's voice");
  mbox.remove();

  console.log("voice-tab.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
