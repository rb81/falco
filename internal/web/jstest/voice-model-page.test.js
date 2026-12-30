// Node test for one voice model's own page (#/settings/voice/<id>, built by
// voiceModelPage in settings-voice-model.js). It checks a local model in every
// download state (facts, host chips, mirror addresses, approve, cancel,
// delete), that polling updates the status without wiping a typed mirror, the
// unknown-model notice, and an online voice's privacy facts, key and
// agreement. It needs the jsdom package; without it the test prints "skipped"
// and passes. Point FALCO_JSDOM at a folder that has jsdom in its
// node_modules to run it.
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { url: "http://localhost/", runScripts: "outside-only", pretendToBeVisual: true });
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
const sample = (plugins) => ({ available: true, prefs: { tts_plugin: "", tts_voice: "", stt_plugin: "", speed: 1, overrides: {}, enabled: false, reply_depth: "deep" }, plugins });

let data = sample([]);
const calls = [];
w.api = async (method, p, body) => {
  calls.push(method + " " + p + (body ? " " + JSON.stringify(body) : ""));
  if (method === "GET" && p === "/api/voice") return { ok: true, status: 200, data };
  return { ok: true, status: 200, data: {} };
};
w.confirmDialog = async () => true;
const text = (el) => el.textContent.replace(/\s+/g, " ");
const toasts = () => [...w.document.querySelectorAll(".toast")].map((t) => text(t));
const button = (box, label) => [...box.querySelectorAll("button")].find((b) => b.textContent === label);

(async () => {
  // A local model that is not downloaded: facts, hosts, mirror, approve.
  data = sample([plugin("s-none", "stt", {})]);
  const box = w.document.createElement("div");
  w.document.body.append(box);
  const stop = await w.voiceModelPage(box, "s-none");
  await tick();
  check(box.querySelector('a.back[href="#/settings/voice"]') !== null, "back link returns to the voice tab");
  check(/Model s-none/.test(w.document.title), "window title names the model");
  const facts = text(box);
  check(/Listening \(speech to text\)/.test(facts) && /Download size/.test(facts) && /100 MB/.test(facts) && /Apache-2\.0/.test(facts) && /Purpose of s-none/.test(facts), "overview states type, size, licence and purpose");
  check(/Not downloaded/.test(facts), "status says not downloaded");
  const chip = box.querySelector(".host-chip");
  check(chip && chip.textContent === "models.example.com", "hosts to approve are listed before any request");
  const mirror = box.querySelector("input[type=url]");
  check(mirror !== null, "a mirror address can be typed");
  const approve = button(box, "Approve and download 100 MB");
  check(approve !== null, "approve button offers the download with its size");
  check(button(box, "Delete files") === undefined, "nothing to delete yet");

  // Typing a mirror moves the host chip and is sent as the override.
  mirror.value = "https://mirror.example.com/r/";
  mirror.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(box.querySelector(".host-chip").textContent === "mirror.example.com", "mirror input moves the host chip");
  calls.length = 0;
  approve.click();
  await tick();
  await tick();
  const put = calls.find((c) => c.startsWith("PUT /api/voice "));
  const post = calls.find((c) => c.startsWith("POST /api/voice/plugins/s-none/download"));
  check(put && put.includes('"s-none/model":"https://mirror.example.com/r/"'), "approving saves the mirror override under its full name: " + put);
  check(post && post.includes("mirror.example.com") && !post.includes("models.example.com"), "download request approves exactly the hosts shown: " + post);
  check(toasts().some((t) => /Download queued/.test(t)), "queuing is confirmed");
  if (typeof stop === "function") stop();
  box.remove();

  // A downloading model: progress, cancel, and polling that keeps a typed mirror.
  const down = plugin("t-down", "tts", { state: "downloading", done: 50 * MB, speed: 2 * MB, file: "model.onnx" });
  data = sample([down]);
  const box2 = w.document.createElement("div");
  w.document.body.append(box2);
  const stop2 = await w.voiceModelPage(box2, "t-down");
  await tick();
  const bar = box2.querySelector("progress");
  check(bar && bar.getAttribute("value") === String(50 * MB) && /50%/.test(text(box2)) && /2 MB\/s/.test(text(box2)) && /model\.onnx/.test(text(box2)), "downloading shows progress, percent, speed and file");
  check(button(box2, "Cancel download") !== null, "a running download can be cancelled");
  const mirror2 = box2.querySelector("input[type=url]");
  mirror2.value = "https://mirror.example.com/r/";
  mirror2.dispatchEvent(new w.Event("input", { bubbles: true }));
  data = sample([Object.assign({}, down, { status: { state: "downloading", done: 60 * MB, total: 100 * MB, speed: 5 * MB, file: "b.bin" } })]);
  await new Promise((r) => setTimeout(r, 1650));
  check(/60%/.test(text(box2)), "polling updates the progress in place");
  check(box2.querySelector("input[type=url]") === mirror2 && mirror2.value === "https://mirror.example.com/r/", "polling never wipes a typed mirror");
  calls.length = 0;
  button(box2, "Cancel download").click();
  await tick();
  check(calls.some((c) => c === "POST /api/voice/plugins/t-down/cancel"), "cancel sends the cancel request");
  if (typeof stop2 === "function") stop2();
  box2.remove();

  // A ready model can be deleted; a failed one shows the reason and Retry.
  data = sample([plugin("t-ready", "tts", { state: "ready", done: 100 * MB, files_done: 2 })]);
  const box3 = w.document.createElement("div");
  w.document.body.append(box3);
  const stop3 = await w.voiceModelPage(box3, "t-ready");
  await tick();
  check(/Ready/.test(text(box3)) && /Downloaded and checked/.test(text(box3)), "ready state is stated");
  check(button(box3, "Approve and download 100 MB") === undefined, "a ready model offers no download");
  calls.length = 0;
  button(box3, "Delete files").click();
  await tick();
  await tick();
  check(calls.some((c) => c === "DELETE /api/voice/plugins/t-ready/files"), "delete sends the delete request");
  check(toasts().some((t) => /Files deleted/.test(t)), "deleting is confirmed");
  if (typeof stop3 === "function") stop3();
  box3.remove();

  data = sample([plugin("t-fail", "tts", { state: "error", error: "model.onnx: the server answered 404" })]);
  const box4 = w.document.createElement("div");
  w.document.body.append(box4);
  const stop4 = await w.voiceModelPage(box4, "t-fail");
  await tick();
  check(/404/.test(text(box4)) && box4.querySelector(".notice.bad") !== null, "a failed download shows its reason");
  check(button(box4, "Retry download") !== null, "a failed download offers Retry");
  if (typeof stop4 === "function") stop4();
  box4.remove();

  // An unknown id says so and offers the way back.
  data = sample([plugin("s-none", "stt", {})]);
  const box5 = w.document.createElement("div");
  w.document.body.append(box5);
  await w.voiceModelPage(box5, "zzz");
  await tick();
  check(/does not exist/.test(text(box5)) && box5.querySelector('a.back[href="#/settings/voice"]') !== null, "unknown model shows a notice and the back link");
  box5.remove();

  // An online voice: privacy facts, a write-only key and the agreement.
  const online = Object.assign(plugin("t-net", "tts", { state: "setup", total: 0 }), { runtime: "remote", sources: [], requirements: {},
    remote: { instance_id: "i", hosts: ["api.example.com"], sends: "The sentences to speak.", not_sent: "Chat, files and keys.", sample_rate: 24000, tags: [], consent: false,
      fields: [{ name: "api_key", label: "API key", type: "string", secret: true, configured: false }] } });
  data = sample([online]);
  const box6 = w.document.createElement("div");
  w.document.body.append(box6);
  await w.voiceModelPage(box6, "t-net");
  await tick();
  const netText = text(box6);
  check(/api\.example\.com/.test(netText) && /The sentences to speak/.test(netText) && /Chat, files and keys/.test(netText), "online page states what is sent and what is not");
  check(/Needs setup/.test(netText), "online page shows its setup state");
  const key = box6.querySelector("input[type=password]");
  check(key !== null && key.value === "", "key box is empty and write-only");
  check(box6.querySelector("input[type=checkbox]") !== null, "agreement box is offered");
  check(button(box6, "Approve and download 100 MB") === undefined && !box6.querySelector("progress"), "online page has no download controls");
  calls.length = 0;
  box6.querySelector("input[type=checkbox]").checked = true;
  box6.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await tick();
  const remote = calls.find((c) => c.startsWith("PUT /api/voice/plugins/t-net/remote"));
  check(remote && remote.includes('"consent":true'), "saving sends the agreement: " + remote);
  box6.remove();

  // A multi-engine plugin: one facts card for the plugin, then one download
  // card per engine with its own state, mirrors and engine-explicit routes.
  const eng = (id, label, detail, status) => ({ id, label, detail, version: "1.0.0",
    voices: [{ id: "v-" + id, label: "Voice " + id, language: "en-US" }], requirements: { min_memory_mb: 1024, webgpu: "none" },
    sources: [{ id: "model", base_url: "https://models.example.com/" + id + "/", override: "", host: "models.example.com", licence: "Apache-2.0", version: "1", redirect_hosts: [] }],
    module_ok: true, status: Object.assign({ state: "none", done: 0, total: 50 * MB, files: 1, files_done: 0 }, status) });
  const multi = (stA, stB) => {
    const a = eng("a", "Alpha", "Best sound", stA), b = eng("b", "Beta", "Quick start", stB);
    return { id: "t-multi", name: "Model t-multi", purpose: "Purpose of t-multi.", kind: "tts", runtime: "browser",
      version: a.version, voices: a.voices, requirements: a.requirements, sources: a.sources, module_ok: true,
      status: a.status, engine: "a", engines: [a, b] };
  };
  data = sample([multi({ state: "ready", done: 50 * MB, files_done: 1 }, {})]);
  const boxM = w.document.createElement("div");
  w.document.body.append(boxM);
  const stopM = await w.voiceModelPage(boxM, "t-multi");
  await tick();
  const cardsM = [...boxM.querySelectorAll("section.card")];
  check(cardsM.length === 3, "plugin facts card plus one card per engine, got " + cardsM.length);
  const titlesM = cardsM.map((c) => text(c.querySelector("h3")));
  check(titlesM[0] === "Model t-multi" && titlesM[1] === "Alpha" && titlesM[2] === "Beta", "cards are titled plugin, then each engine: " + titlesM);
  check(/Engines/.test(text(cardsM[0])) && /Alpha, Beta/.test(text(cardsM[0])), "plugin card lists the engines");
  check(/Best sound/.test(text(cardsM[1])) && /Quick start/.test(text(cardsM[2])), "each engine card shows its tradeoff line");
  check(/Ready/.test(text(cardsM[1])) && /Not downloaded/.test(text(cardsM[2])), "each engine card shows its own state");
  check(/Voice a/.test(text(cardsM[1])) && /Voice b/.test(text(cardsM[2])), "each engine card lists its own voices");

  // Approving the second engine saves its mirror under the engine's full key
  // and posts to the engine-explicit route with that engine's hosts.
  const mirrorB = cardsM[2].querySelector("input[type=url]");
  mirrorB.value = "https://mirror.example.com/b/";
  mirrorB.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(cardsM[2].querySelector(".host-chip").textContent === "mirror.example.com", "the engine's mirror moves its own host chip");
  check(cardsM[1].querySelector(".host-chip").textContent === "models.example.com", "the other engine's chip is untouched");
  calls.length = 0;
  button(cardsM[2], "Approve and download 50 MB").click();
  await tick();
  await tick();
  const putM = calls.find((c) => c.startsWith("PUT /api/voice "));
  const postM = calls.find((c) => c.startsWith("POST /api/voice/plugins/t-multi/engines/b/download"));
  check(putM && putM.includes('"t-multi/b/model":"https://mirror.example.com/b/"'), "the mirror is saved under the engine's full key: " + putM);
  check(postM && postM.includes("mirror.example.com") && !postM.includes("models.example.com"), "the engine download approves its own hosts: " + postM);
  check(!calls.some((c) => c.includes("/plugins/t-multi/download")), "no plugin-level download request for an engine");
  if (typeof stopM === "function") stopM();
  boxM.remove();

  // Polling updates one engine's card in place and never wipes a typed mirror
  // in the other; cancel and delete use the engine-explicit routes.
  data = sample([multi({ state: "downloading", done: 10 * MB, speed: 1 * MB, file: "a.bin" }, { state: "ready", done: 50 * MB, files_done: 1 })]);
  const boxN = w.document.createElement("div");
  w.document.body.append(boxN);
  const stopN = await w.voiceModelPage(boxN, "t-multi");
  await tick();
  const cardsN = [...boxN.querySelectorAll("section.card")];
  const mirrorN = cardsN[2].querySelector("input[type=url]");
  mirrorN.value = "https://mirror.example.com/b/";
  mirrorN.dispatchEvent(new w.Event("input", { bubbles: true }));
  data = sample([multi({ state: "downloading", done: 40 * MB, total: 50 * MB, speed: 2 * MB, file: "a.bin" }, { state: "ready", done: 50 * MB, files_done: 1 })]);
  await new Promise((r) => setTimeout(r, 1650));
  check(/80%/.test(text(cardsN[1])), "polling updates the downloading engine's card");
  check(cardsN[2].querySelector("input[type=url]") === mirrorN && mirrorN.value === "https://mirror.example.com/b/", "polling never wipes the other engine's typed mirror");
  calls.length = 0;
  button(cardsN[1], "Cancel download").click();
  await tick();
  check(calls.some((c) => c === "POST /api/voice/plugins/t-multi/engines/a/cancel"), "cancel uses the engine-explicit route");
  calls.length = 0;
  button(cardsN[2], "Delete files").click();
  await tick();
  await tick();
  check(calls.some((c) => c === "DELETE /api/voice/plugins/t-multi/engines/b/files"), "delete uses the engine-explicit route");
  if (typeof stopN === "function") stopN();
  boxN.remove();

  console.log("voice-model-page.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
