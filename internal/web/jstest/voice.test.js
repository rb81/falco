// Node test for the voice scripts that run in the browser: the message
// validators and the sandboxed frame runtime. It loads the real files into a
// fake window and exits non-zero on the first failed check. Run by
// voice_js_test.go; it needs only Node, no packages.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const dir = path.join(__dirname, "..", "static");
const posted = [];
const parent = { postMessage: (m) => posted.push(m) };
const listeners = {};
const ctx = vm.createContext({
  window: { parent, addEventListener: (n, f) => { listeners[n] = f; } },
  AbortController, console, Float32Array, setTimeout, URL,
  location: { href: "https://falco.test/voice/host/p", pathname: "/voice/host/p" },
});
// const declarations are not globals of the context, so read them back out.
const load = (f, name) => vm.runInContext(fs.readFileSync(path.join(dir, f), "utf8") + "\n;" + name, ctx, { filename: f });
const P = load("voice-protocol.js", "VoiceProtocol");
ctx.VoiceProtocol = P;
const F = load("voice-frame.js", "FalcoVoice");
const run = (code) => vm.runInContext(code, ctx);

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

// ---- validators ----
const f32 = (len) => run("new Float32Array(" + len + ")");
check(P.toFrame({ type: "init", id: 1, base: "/voice/model/abc-1/" }) !== null, "init ok");
check(P.toFrame({ type: "init", id: 1, base: "https://evil.example/" }) === null, "init foreign base");
check(P.toFrame({ type: "init", id: 1, base: "/voice/model/../x/" }) === null, "init traversal base");
check(P.toFrame({ type: "init", id: 0, base: "/voice/model/a/" }) === null, "init zero id");
check(P.toFrame({ type: "speak", id: 2, text: "hi", voice: "af_heart", speed: 1 }) !== null, "speak ok");
check(P.toFrame({ type: "speak", id: 2, text: "x".repeat(P.MAX_TEXT + 1), voice: "", speed: 1 }) === null, "speak too long");
check(P.toFrame({ type: "speak", id: 2, text: "hi", voice: "../x", speed: 1 }) === null, "speak bad voice");
check(P.toFrame({ type: "speak", id: 2, text: "hi", voice: "", speed: 9 }) === null, "speak bad speed");
check(P.toFrame({ type: "speak", id: 2, text: "hi", voice: "", speed: NaN }) === null, "speak NaN speed");
check(P.toFrame({ type: "transcribe", id: 3, audio: f32(16000), rate: 16000 }) !== null, "transcribe ok");
check(P.toFrame({ type: "transcribe", id: 3, audio: f32(16000), rate: 44100 }) === null, "transcribe wrong rate");
check(P.toFrame({ type: "transcribe", id: 3, audio: f32(P.MAX_AUDIO_SAMPLES + 1), rate: 16000 }) === null, "transcribe too long");
check(P.toFrame({ type: "transcribe", id: 3, audio: [1, 2], rate: 16000 }) === null, "transcribe plain array");
check(P.toFrame({ type: "nope" }) === null && P.toFrame(null) === null && P.toFrame([]) === null && P.toFrame("x") === null, "junk");
const clean = P.toFrame({ type: "cancel", id: 0, extra: "x" });
check(clean && !("extra" in clean), "unknown fields dropped");
check(P.fromFrame({ type: "audio", id: 1, pcm: f32(10), rate: 24000 }) !== null, "audio ok");
check(P.fromFrame({ type: "audio", id: 1, pcm: f32(P.MAX_SAMPLES + 1), rate: 24000 }) === null, "audio too big");
check(P.fromFrame({ type: "audio", id: 1, pcm: f32(10), rate: 1 }) === null, "audio bad rate");
check(P.fromFrame({ type: "ready", id: 1, kind: "other" }) === null, "ready bad kind");
check(P.fromFrame({ type: "error", id: 1, code: "x", message: "m".repeat(301) }) === null, "error message too long");
check(P.fromFrame({ type: "text", id: 1, text: "hello" }).text === "hello", "text ok");

// ---- frame runtime ----
const msg = (data, source) => listeners.message({ data, source: source || parent });
const tick = () => new Promise((r) => setTimeout(r, 5));
(async () => {
  msg({ type: "init", id: 1, base: "/voice/model/p/" });
  await tick();
  check(posted.pop().code === "no_module", "init without module fails");

  let abortedSeen = false;
  F.register({
    kind: "tts",
    init: async ({ progress }) => { progress("model", 5, 10); },
    speak: async ({ text, signal, emit }) => {
      emit(f32(4), 24000);
      if (text === "wait") await new Promise((res) => signal.addEventListener("abort", () => { abortedSeen = true; res(); }));
    },
  });
  F.register({ kind: "stt", init: async () => {} });
  msg({ type: "init", id: 2, base: "/voice/model/p/" });
  await tick();
  check(posted.some((m) => m.type === "progress") && posted.pop().type === "ready", "init reports ready");

  posted.length = 0;
  msg({ type: "speak", id: 3, text: "one", voice: "", speed: 1 }, { other: true });
  await tick();
  check(posted.length === 0, "messages from other windows are ignored");
  msg({ type: "speak", id: 3, text: "one", voice: "", speed: 1 });
  await tick();
  check(posted.map((m) => m.type).join() === "audio,done", "speak streams audio then done");

  posted.length = 0;
  msg({ type: "speak", id: 4, text: "wait", voice: "", speed: 1 });
  await tick();
  msg({ type: "speak", id: 5, text: "second", voice: "", speed: 1 });
  await tick();
  check(posted.some((m) => m.type === "error" && m.code === "busy" && m.id === 5), "second job refused while busy");
  msg({ type: "cancel", id: 4 });
  await tick();
  check(abortedSeen && !posted.some((m) => m.type === "done" && m.id === 4), "cancel aborts without done");
  msg({ type: "speak", id: 6, text: "again", voice: "", speed: 1 });
  await tick();
  check(posted.some((m) => m.type === "done" && m.id === 6), "a new job runs after cancel");

  posted.length = 0;
  msg({ type: "transcribe", id: 7, audio: f32(100), rate: 16000 });
  await tick();
  check(posted.pop().code === "not_ready", "tts module refuses transcribe");
  msg({ type: "speak", id: 8, text: "x".repeat(5000), voice: "", speed: 1 });
  await tick();
  check(posted.length === 0, "invalid message is dropped silently");
  console.log("ok " + n + " checks");
})();
