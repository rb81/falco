// Node test for reference markers: one marker alone on a line, or several
// joined by plain separators, become cards; any other line stays text. It needs
// no DOM, so it always runs.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const ctx = vm.createContext({});
const file = path.join(__dirname, "..", "static", "refs.js");
new vm.Script(fs.readFileSync(file, "utf8") + "\nthis.refMarkers = refMarkers;", { filename: "refs.js" }).runInContext(ctx);
function check(ok, what) { if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const marks = (line) => JSON.stringify(ctx.refMarkers(line));

check(marks("![A](ref:contact/3)") === '[["A","contact","3"]]', "single marker");
check(marks("![A](ref:contact/3) \u00b7 ![B](ref:message/15)") === '[["A","contact","3"],["B","message","15"]]', "two markers with a middle dot");
check(marks("![A](ref:file/x)![B](ref:file/y)") === '[["A","file","x"],["B","file","y"]]', "markers with no space");
check(marks("![A](ref:a/1), ![B](ref:b/2) | ![C](ref:c/3)") === '[["A","a","1"],["B","b","2"],["C","c","3"]]', "comma and bar separators");
check(ctx.refMarkers("See ![A](ref:contact/3)") === null, "text before a marker keeps the line as text");
check(ctx.refMarkers("![A](ref:contact/3) and ![B](ref:message/15)") === null, "words between markers keep the line as text");
check(ctx.refMarkers("![A](ref:Bad/3)") === null, "bad type stays text");
check(ctx.refMarkers("plain") === null, "no marker");
console.log("ok");
