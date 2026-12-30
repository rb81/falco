// Node test for running a voice module in a worker: the frame starts a worker,
// talks to it through the worker runtime (voice-worker.js), copies audio out,
// drops late messages of a cancelled job and falls back to the frame when no
// worker can start. A fake Worker runs the real worker runtime in its own
// context, so only the browser's Worker class is simulated. Needs only Node.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const dir = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(dir, f), "utf8");
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = (ms) => new Promise((r) => setTimeout(r, ms || 10));

// makeWorkerClass returns a Worker class whose scope runs voice-worker.js and
// then a stub module (what importScripts would load in a browser).
function makeWorkerClass(moduleSrc, log) {
  return class FakeWorker {
    constructor() {
      const self = {};
      const handlers = [];
      self.addEventListener = (t, f) => { if (t === "message") handlers.push(f); };
      self.postMessage = (m) => setTimeout(() => this.onmessage && this.onmessage({ data: m }), 0);
      const scope = vm.createContext({ self, setTimeout, AbortController, Float32Array, String, Error, Promise, log });
      vm.runInContext(read("voice-worker.js") + "\n;globalThis.FalcoVoice = FalcoVoice;", scope);
      vm.runInContext(moduleSrc, scope);
      this.send = (m) => handlers.forEach((h) => h({ data: m }));
      this.terminated = false;
    }
    postMessage(m) { setTimeout(() => this.send(m), 0); }
    terminate() { this.terminated = true; }
  };
}

// newFrame loads the real frame runtime with the given Worker (or none) and
// the engine global a multi-engine host page would set (or none). It also
// records the boot blob of every worker the frame starts.
function newFrame(Worker, engine) {
  const posted = [];
  const boots = [];
  const parent = { postMessage: (m) => posted.push(m) };
  const listeners = {};
  class U extends URL { static createObjectURL(b) { boots.push(b.p.join("")); return "blob:test"; } }
  const ctx = vm.createContext({
    window: { parent, addEventListener: (t, f) => { listeners[t] = f; } },
    AbortController, console, Float32Array, setTimeout, clearTimeout, URL: U, Blob: class { constructor(p) { this.p = p; } },
    location: { href: "https://falco.test/voice/host/p", pathname: "/voice/host/p" }, Worker,
  });
  if (engine) ctx.FALCO_VOICE_ENGINE = engine;
  const load = (f, name) => vm.runInContext(read(f) + "\n;" + name, ctx);
  ctx.VoiceProtocol = load("voice-protocol.js", "VoiceProtocol");
  const F = load("voice-frame.js", "FalcoVoice");
  return { F, posted, boots, msg: (data) => listeners.message({ data, source: parent }) };
}

const MOD = `FalcoVoice.register({ kind: "tts",
  init: async ({ base, progress }) => { log.push("init " + base); progress("model", 1, 2); },
  speak: async ({ text, signal, emit }) => {
    const shared = new Float32Array([0.5, 0.25]); emit(shared, 24000); shared[0] = 9;
    if (text === "slow") await new Promise((r) => setTimeout(r, 30));
    emit(new Float32Array(3), 24000);
  } });`;

(async () => {
  // A module that runs in a worker streams audio, and the audio is a copy.
  const log = [];
  const W = makeWorkerClass(MOD, log);
  const a = newFrame(W);
  a.F.register({ kind: "tts", init: async () => { log.push("INLINE"); }, speak: async () => {} });
  a.msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick(50);
  check(a.posted.some((m) => m.type === "progress" && m.stage === "in a worker"), "progress says the worker runs it");
  check(a.posted.some((m) => m.type === "progress" && m.stage === "model"), "worker progress is relayed");
  check(a.posted.pop().type === "ready", "worker init reports ready");
  check(log[0] === "init https://falco.test/voice/model/p/" && !log.includes("INLINE"), "model gets an absolute address and the frame copy stays idle");
  a.posted.length = 0;
  a.msg({ type: "speak", id: 2, text: "hi", voice: "", speed: 1 });
  await tick(50);
  const audio = a.posted.filter((m) => m.type === "audio");
  check(audio.length === 2 && audio[0].pcm[0] === 0.5, "worker audio is a copy of the engine's memory");
  check(a.posted[a.posted.length - 1].type === "done", "worker speak ends with done");

  // Cancel drops the rest of the job and a later job still works.
  a.posted.length = 0;
  a.msg({ type: "speak", id: 3, text: "slow", voice: "", speed: 1 });
  await tick(5);
  a.msg({ type: "cancel", id: 3 });
  await tick(60);
  check(!a.posted.some((m) => m.type === "done" && m.id === 3), "cancelled worker job sends no done");
  a.msg({ type: "speak", id: 4, text: "hi", voice: "", speed: 1 });
  await tick(50);
  check(a.posted.some((m) => m.type === "done" && m.id === 4), "a job after cancel runs");

  // No Worker support: the frame runs the module itself.
  const b = newFrame(undefined);
  const inline = [];
  b.F.register({ kind: "tts", init: async ({ base }) => { inline.push(base); }, speak: async () => {} });
  b.msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick(20);
  check(inline[0] === "https://falco.test/voice/model/p/" && b.posted.pop().type === "ready", "falls back to the frame without Worker");

  // A worker that never boots is given up on, and one whose model fails to load too.
  const Broken = class { constructor() { throw new Error("blocked"); } };
  const c = newFrame(Broken);
  const cl = [];
  c.F.register({ kind: "tts", init: async () => { cl.push("inline"); }, speak: async () => {} });
  c.msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick(20);
  check(cl.length === 1 && c.posted.pop().type === "ready", "falls back when a worker cannot start");

  const FailInit = makeWorkerClass(MOD.replace("log.push(\"init \" + base);", "throw new Error(\"no wasm\");"), []);
  const d = newFrame(FailInit);
  const dl = [];
  d.F.register({ kind: "tts", init: async () => { dl.push("inline"); }, speak: async () => {} });
  d.msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick(50);
  check(dl.length === 1 && d.posted.pop().type === "ready", "falls back when the model fails in the worker");

  // A multi-engine plugin: the host page's engine script set the global, so
  // the frame appends the engine's folder to the model base and starts the
  // worker on the engine-explicit module address.
  const el = [];
  const e = newFrame(makeWorkerClass(MOD, el), "qa");
  e.F.register({ kind: "tts", init: async () => { el.push("INLINE"); }, speak: async () => {} });
  e.msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick(50);
  check(el[0] === "init https://falco.test/voice/model/p/qa/" && !el.includes("INLINE"), "the worker gets the engine's folder in the model base");
  check(e.boots.length === 1 && e.boots[0].includes("/voice/module/p/qa.js"), "the worker loads the engine-explicit module address");
  check(e.posted.pop().type === "ready", "engine init reports ready");

  // The same global with no Worker: the frame's own copy of the module gets
  // the engine base too.
  const f2 = newFrame(undefined, "fast");
  const inl = [];
  f2.F.register({ kind: "tts", init: async ({ base }) => { inl.push(base); }, speak: async () => {} });
  f2.msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick(20);
  check(inl[0] === "https://falco.test/voice/model/p/fast/" && f2.posted.pop().type === "ready", "the frame copy gets the engine base as well");
  console.log("ok " + n + " checks");
})();
