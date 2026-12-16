// Node test for the pure parts of the voice speed test (voice-bench.js): the
// word comparison and the percentile helper. The timing code needs a real
// browser and is checked by running the test there.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const sandbox = {};
vm.createContext(sandbox);
new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", "voice-bench.js"), "utf8") + "\nthis.benchWER = benchWER; this.benchPercentile = benchPercentile;").runInContext(sandbox);

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

check(sandbox.benchWER("Hello there.", "hello THERE") === 0, "case and punctuation are ignored");
check(sandbox.benchWER("one two three four", "one too three four") === 0.25, "one wrong word in four");
check(sandbox.benchWER("one two", "") === 1, "nothing heard is a full miss");
check(sandbox.benchWER("", "") === 0 && sandbox.benchWER("", "extra") === 1, "empty input");
check(sandbox.benchPercentile([1, 2, 3, 4, 100], 0.5) === 3, "median");
check(sandbox.benchPercentile([], 0.95) === 0, "empty list");
console.log("bench.test.js: " + n + " checks passed");
