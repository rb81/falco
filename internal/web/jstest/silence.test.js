// Node test for the silence gate that ends a voice recording: it must wait
// for speech, end after the quiet hangover, ignore short blips and a short
// pause, and give up when nothing is said. No browser needed.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const sandbox = { Map, Math, window: {} };
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(path.join(__dirname, "..", "static", "voice-client.js"), "utf8") + "\n;this.silenceGate = silenceGate;", sandbox);

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

// run feeds a loudness pattern, one reading per 100 ms, and returns the time it fired (or -1).
function run(pattern, gate = sandbox.silenceGate()) {
  for (let i = 0; i < pattern.length; i++) if (gate.push(pattern[i], i * 100)) return i * 100;
  return -1;
}
const quiet = (ms) => new Array(ms / 100).fill(0.005);
const loud = (ms) => new Array(ms / 100).fill(0.2);

const done = run([...quiet(500), ...loud(2000), ...quiet(3000)]);
check(done >= 3800 && done <= 4300, "ends about 1.5 s after speech stops, got " + done);
check(run([...quiet(500), ...loud(2000), ...quiet(1000), ...loud(1000), ...quiet(500)]) === -1, "a one second pause does not end it");
check(run([...quiet(500), ...loud(100), ...quiet(5000)]) === -1, "a short blip is not speech");
check(run([...quiet(12000)]) >= 10000, "gives up after the no-speech time");
check(run(new Array(120).fill(0.03)) >= 10000, "steady background noise is not mistaken for speech");
console.log("ok " + n + " checks");
