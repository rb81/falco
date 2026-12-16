// Node test for the shared speaker's buffering: a voice that is fast enough
// starts playing after its first chunk, a voice slower than real time is held
// back until the rest can keep up, and stop() drops everything. No browser
// needed: the frame and Web Audio are small stubs.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const pushed = []; // [time, seconds] of each piece handed to the (stub) audio output
const t0 = Date.now();
let synthMs = 0;
let audioSamples = 0;
class AC {
  constructor() { this.currentTime = 0; this.state = "running"; this.destination = {}; AC.made++; }
  close() { AC.closed++; }
  createAnalyser() { return { connect() {}, getByteFrequencyData() {}, frequencyBinCount: 16 }; }
  createBuffer(n, len, rate) { return { duration: len / rate, copyToChannel() {} }; }
  createBufferSource() { const s = { connect() {}, start() { pushed.push([Date.now() - t0, s.buffer.duration]); }, stop() {} }; return s; }
}
AC.made = 0; AC.closed = 0;
const sent = [];
const frames = new Map();
const sandbox = {
  AbortController, Uint8Array, DataView, parseInt, JSON, Error, csrf: "tok",
  fetch: async (url, o) => {
    sent.push([url, JSON.parse(o.body), o.headers]);
    // 3 samples (6 bytes) delivered as 3 + 3 bytes would break without the carry; use 1 + 5.
    const parts = [new Uint8Array([0x00]), new Uint8Array([0x40, 0x00, 0xc0, 0xff, 0x7f])];
    let i = 0;
    return { ok: true, headers: { get: () => "24000" }, body: { getReader: () => ({ read: async () => (i < parts.length ? { done: false, value: parts[i++] } : { done: true }) }) } };
  },
  window: { AudioContext: AC }, performance, Map, Set, Float32Array, Uint8Array, Promise, setTimeout, Math, console,
  voiceFrames: frames,
  voiceFrame: (id) => frames.get(id) || (frames.set(id, {
    init: async () => {},
    speak: async (text, voice, speed, onAudio) => { await new Promise((r) => setTimeout(r, synthMs)); onAudio(new Float32Array(audioSamples), 1000); },
    cancel() {},
  }), frames.get(id)),
};
vm.createContext(sandbox);
new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", "voice-speaker.js"), "utf8")).runInContext(sandbox);
const Speaker = vm.runInContext("Speaker", sandbox);
function check(ok, what) { if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const chunks = ["a".repeat(100), "b".repeat(100), "c".repeat(100)];

(async () => {
  await Speaker.use({ id: "v" }, { tts_voice: "x", speed: 1 });
  // Fast voice: one second of audio per 5 ms of work. Playback starts after the first chunk.
  synthMs = 5; audioSamples = 1000;
  pushed.length = 0;
  await Speaker.say(chunks, "k");
  await wait(120);
  check(pushed.length === 3 && pushed[0][0] < pushed[2][0] + 1, "fast voice plays every chunk");
  Speaker.stop();
  // Slow voice: 150 ms of work per 100 ms of audio. Playback is held until the last chunk is ready.
  synthMs = 150; audioSamples = 100;
  pushed.length = 0;
  await Speaker.say(chunks, "k");
  await wait(220);
  check(pushed.length === 0, "slow voice is held back at first (got " + pushed.length + ")");
  await wait(400);
  check(pushed.length === 3, "slow voice plays everything once buffered");
  Speaker.stop();
  check(Speaker.state === "idle", "stop goes idle");
  // add queues behind what is playing instead of cutting it off.
  synthMs = 5; audioSamples = 1000;
  pushed.length = 0;
  await Speaker.say(["a".repeat(50)], "live");
  await Speaker.add(["b".repeat(50)], "live");
  await wait(120);
  check(pushed.length === 2, "added chunks are spoken after the earlier ones (got " + pushed.length + ")");
  Speaker.stop();
  // Online voice: audio comes from the server, odd byte splits are rejoined, nothing but text, voice and speed is sent.
  pushed.length = 0;
  await Speaker.use({ id: "net", remote: true }, { tts_voice: "bella", speed: 1.1 });
  await Speaker.say(["Hello there."], "k");
  await wait(60);
  check(sent.length === 1 && sent[0][0] === "/api/voice/speak", "online voice posts to the server");
  check(JSON.stringify(Object.keys(sent[0][1]).sort()) === '["plugin","speed","text","voice"]', "online request holds only text, voice and speed");
  check(sent[0][2]["X-Falco-CSRF"] === "tok", "online request carries the CSRF token");
  check(pushed.length === 1 && Math.abs(pushed[0][1] - 3 / 24000) < 1e-9, "three samples arrive intact across a split byte");
  // release frees the audio output; the next sound opens a new one.
  Speaker.release();
  check(AC.closed === 1 && Speaker.state === "idle", "release closes the audio context");
  pushed.length = 0;
  await Speaker.say(["Again."], "k");
  await wait(60);
  check(AC.made === 2 && pushed.length === 1, "speaking after release opens a fresh audio context");
  Speaker.stop();
  console.log("ok");
})();
