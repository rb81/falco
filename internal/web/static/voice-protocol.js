// Falco web UI: the message format between the chat page and a voice plugin's
// sandboxed frame. The frame has an opaque origin and runs the plugin's model
// code; the page and the frame only talk through postMessage, and both sides
// check every message with the functions below before acting on it. A message
// that does not match is dropped, unknown fields are never passed on, and every
// size is bounded. This file is plain data checking, so it also runs in Node
// for tests and is loaded by both the page and the frame (see docs/voice.md).
//
// Page to frame: init, speak, transcribe, cancel.
// Frame to page: hello, progress, ready, audio, done, text, error.
"use strict";

const VoiceProtocol = (() => {
  const MAX_TEXT = 1024;
  const MAX_REPLY_TEXT = 8192;
  const MAX_SAMPLES = 2000000;
  const MAX_AUDIO_SAMPLES = 16000 * 60;
  const BASE = /^\/voice\/model\/[a-z0-9]+(?:-[a-z0-9]+)*\/$/;
  const VOICE = /^[a-z0-9][a-z0-9_-]{0,63}$/;
  const isId = (n) => Number.isInteger(n) && n > 0 && n < 2147483648;
  const isNum = (n, lo, hi) => typeof n === "number" && Number.isFinite(n) && n >= lo && n <= hi;
  const isStr = (s, max) => typeof s === "string" && s.length > 0 && s.length <= max;
  const isFloats = (a, max) => a instanceof Float32Array && a.length > 0 && a.length <= max;
  const plain = (m) => m !== null && typeof m === "object" && !Array.isArray(m);

  // toFrame checks a page-to-frame message and returns a clean copy, or null.
  function toFrame(m) {
    if (!plain(m)) return null;
    switch (m.type) {
      case "init":
        return isId(m.id) && typeof m.base === "string" && BASE.test(m.base) ? { type: "init", id: m.id, base: m.base } : null;
      case "speak":
        return isId(m.id) && isStr(m.text, MAX_TEXT) && typeof m.voice === "string" && (m.voice === "" || VOICE.test(m.voice)) && isNum(m.speed, 0.5, 2)
          ? { type: "speak", id: m.id, text: m.text, voice: m.voice, speed: m.speed } : null;
      case "transcribe":
        return isId(m.id) && isFloats(m.audio, MAX_AUDIO_SAMPLES) && m.rate === 16000 ? { type: "transcribe", id: m.id, audio: m.audio, rate: 16000 } : null;
      case "cancel":
        return isId(m.id) || m.id === 0 ? { type: "cancel", id: m.id } : null;
      default:
        return null;
    }
  }

  // fromFrame checks a frame-to-page message and returns a clean copy, or null.
  function fromFrame(m) {
    if (!plain(m)) return null;
    switch (m.type) {
      case "hello":
        return { type: "hello" };
      case "progress":
        return isId(m.id) && isStr(m.stage, 40) && isNum(m.done, 0, 1e12) && isNum(m.total, 0, 1e12) ? { type: "progress", id: m.id, stage: m.stage, done: m.done, total: m.total } : null;
      case "ready":
        return isId(m.id) && (m.kind === "tts" || m.kind === "stt") ? { type: "ready", id: m.id, kind: m.kind } : null;
      case "audio":
        return isId(m.id) && isFloats(m.pcm, MAX_SAMPLES) && isNum(m.rate, 8000, 48000) ? { type: "audio", id: m.id, pcm: m.pcm, rate: m.rate } : null;
      case "done":
        return isId(m.id) ? { type: "done", id: m.id } : null;
      case "text":
        return isId(m.id) && typeof m.text === "string" && m.text.length <= MAX_REPLY_TEXT ? { type: "text", id: m.id, text: m.text } : null;
      case "error":
        return (isId(m.id) || m.id === 0) && isStr(m.code, 40) && typeof m.message === "string" && m.message.length <= 300 ? { type: "error", id: m.id, code: m.code, message: m.message } : null;
      default:
        return null;
    }
  }

  return { toFrame, fromFrame, MAX_TEXT, MAX_SAMPLES, MAX_AUDIO_SAMPLES };
})();
