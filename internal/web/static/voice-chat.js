// Falco web UI: voice mode for the chat screen. In voice mode the text box is
// replaced, inside the same box, by speech controls: a status line that screen
// readers announce, a talk button (hold it, or press Space or Enter once to
// start and again to stop) and a button to silence the reply. The icon button
// beside them goes back to the keyboard. The
// speech model and the voice model run in sandboxed frames (voice-client.js);
// replies arrive as "speech" events and are spoken sentence by sentence. The
// page only sends text to the server: audio stays in the browser.
"use strict";

const VOICE_HOLD_MS = 400; // a press shorter than this toggles instead of holding

// voiceUI builds the voice controls for one chat. env gives it what it needs:
// send(text) sends a message in voice mode and resolves to true on success,
// problem(text) shows an error, setTextHidden(bool) swaps the composer,
// setHint(text) sets the line under it (empty restores the default),
// running() says whether a reply is in progress. It returns the controls to
// place (the bar fills the composer box) and the hooks the chat calls.
function voiceUI(env) {
  let on = false;
  let phase = "off"; // off, loading, idle, listening, transcribing, thinking, speaking
  let cfg = null; // {prefs, stt, tts} from /api/voice
  let rec = null;
  let pressAt = 0;
  let down = false; // the talk button or key is being held, so silence must not end the recording
  const wave = speakerWave();

  const status = h("span", { class: "voice-status", role: "status", "aria-live": "polite" });
  const light = h("span", { class: "voice-light" });
  const talk = h("button", { type: "button", class: "btn primary talk", "aria-pressed": "false" }, icon("mic"), h("span", {}, "Talk"));
  const quiet = h("button", { type: "button", class: "btn", hidden: true, onclick: () => { cancelSpeech(); setPhase("idle"); } }, icon("stop"), h("span", {}, "Stop speaking"));
  const HINT = "Hold the button, or press Space once to start and again to stop.";
  // bar fills the composer box while voice mode is on: state on the left, buttons on the right.
  const bar = h("div", { class: "voice-bar", role: "group", "aria-label": "Voice controls", hidden: true },
    h("div", { class: "voice-state" }, light, status, wave.el), quiet, talk);
  const toggle = iconButton("mic", "Talk instead of typing", () => (on ? leave() : enter()), "voice-toggle");
  // The microphone shows only while voice mode is on in Settings, Voice and
  // the chosen listening model is ready to use — downloaded (or set up, for an
  // online voice) with its module intact. Without one the button would only
  // lead to a refusal, so it stays hidden; the per-message read-aloud buttons
  // are not affected. The check is async, so the button shows until the answer
  // arrives; enter() checks again before starting.
  api("GET", "/api/voice").then((r) => {
    if (!r.ok) return;
    if (!r.data.available) { toggle.hidden = true; return; }
    const prefs = r.data.prefs || {};
    const stt = (r.data.plugins || []).find((p) => p.id === prefs.stt_plugin);
    const ready = !!stt && !!stt.status && stt.status.state === "ready" && !!stt.module_ok;
    if (prefs.enabled === false || !ready) toggle.hidden = true;
  });

  const LABELS = {
    loading: ["busy", "Loading the voice models…"], idle: ["ok", "Ready. Press Talk."], listening: ["bad", "Listening… stop talking, release or press again to send."],
    transcribing: ["busy", "Turning your speech into text…"], thinking: ["busy", "Thinking…"], speaking: ["ok", "Speaking…"],
  };

  // setPhase updates the state text, the light and the buttons.
  function setPhase(p, text) {
    phase = p;
    const [kind, label] = LABELS[p] || ["off", ""];
    status.textContent = text || label;
    light.replaceChildren(statusLight(kind, "")); // the status text beside it carries the meaning
    talk.setAttribute("aria-pressed", String(p === "listening"));
    talk.querySelector("span").textContent = p === "listening" ? "Stop and send" : "Talk";
    quiet.hidden = p !== "speaking";
    wave.el.hidden = p !== "speaking";
    if (p === "speaking") wave.start(); else wave.stop();
    talk.disabled = p === "loading" || p === "transcribing";
  }

  // setToggle shows the keyboard icon while voice is on (it goes back to typing) and the microphone otherwise.
  function setToggle(voiceOn) {
    const label = voiceOn ? "Back to typing" : "Talk instead of typing";
    toggle.setAttribute("aria-label", label);
    toggle.title = label;
    toggle.replaceChildren(icon(voiceOn ? "edit" : "mic"));
  }

  // enter turns voice mode on after checking the models are chosen and downloaded.
  async function enter() {
    sessionStorage.removeItem("falco.voice");
    const r = await api("GET", "/api/voice");
    if (!r.ok || !r.data.available) { env.problem("Voice is not available in this build."); return; }
    if (r.data.prefs && r.data.prefs.enabled === false) { env.problem("Voice mode is off. Turn it on in Settings, Voice."); return; }
    const byId = (id) => r.data.plugins.find((p) => p.id === id);
    const stt = byId(r.data.prefs.stt_plugin);
    const tts = byId(r.data.prefs.tts_plugin);
    if (!stt) { env.problem("Choose a listening model in Settings, Voice first."); return; }
    if (!enginePicked(stt)) { env.problem("Pick a listening engine in Settings, Voice first."); return; }
    if (stt.status.state !== "ready" || !stt.module_ok) { env.problem("Download the listening model on its page in Settings, Voice first."); return; }
    cfg = { prefs: r.data.prefs, stt, tts: tts && tts.status.state === "ready" && tts.module_ok ? tts : null };
    on = true;
    sessionStorage.setItem("falco.voice", "1");
    setToggle(true);
    bar.hidden = false;
    env.setTextHidden(true);
    env.setHint(HINT);
    talk.focus();
    setPhase("loading");
    try {
      const jobs = [initFrame(cfg.stt, "speech recognition")];
      if (cfg.tts) jobs.push(Speaker.use(cfg.tts, cfg.prefs, progress("voice")));
      await Promise.all(jobs);
    } catch (e) {
      env.problem("Could not load the voice models: " + e.message);
      leave();
      return;
    }
    if (!on) return;
    setPhase(env.running() ? "thinking" : "idle");
    if (!cfg.tts) env.setHint("No speaking voice is ready, so replies are shown but not spoken. Set one up in Settings, Voice.");
    announce("Voice mode on.");
  }

  // progress shows a model's loading percentage in the status line.
  function progress(label) {
    return (m) => { if (m.total > 0 && phase === "loading") status.textContent = "Loading " + label + "… " + Math.min(100, Math.round(100 * m.done / m.total)) + "%"; };
  }

  // initFrame loads one plugin's model and shows its progress.
  function initFrame(p, label) {
    return voiceFrame(p.id, p.kind).init(progress(label));
  }

  // leave turns voice mode off and releases the microphone and speaker.
  function leave() {
    on = false;
    sessionStorage.removeItem("falco.voice");
    cancelSpeech();
    Speaker.release();
    if (rec) { rec.cancel(); rec = null; }
    setPhase("off");
    bar.hidden = true;
    setToggle(false);
    env.setTextHidden(false);
    env.setHint("");
    toggle.focus();
  }

  // begin starts recording (and silences any reply that is being spoken).
  async function begin() {
    if (!on || rec || phase === "loading" || phase === "transcribing") return;
    cancelSpeech();
    try {
      rec = await startRecording(() => { if (phase === "listening" && !down) end(); });
    } catch (e) {
      setPhase("idle");
      env.problem(e && e.name === "NotAllowedError" ? "The browser blocked the microphone. Allow it for this site and try again." : "Could not use the microphone: " + (e.message || e));
      return;
    }
    pressAt = Date.now();
    setPhase("listening");
  }

  // end stops recording, turns the speech into text and sends it.
  async function end() {
    const r = rec;
    if (!r) return;
    rec = null;
    setPhase("transcribing");
    try {
      const text = (await voiceFrame(cfg.stt.id, "stt").transcribe(await r.stop())).trim();
      if (!on) return;
      if (!text) { setPhase("idle", "I did not hear anything. Try again."); return; }
      setPhase("thinking");
      if (!(await env.send(text))) setPhase("idle");
    } catch (e) {
      if (!on) return;
      setPhase("idle");
      env.problem("Could not understand the recording: " + e.message);
    }
  }

  // pressStart and pressEnd implement hold-to-talk with a tap-to-toggle fallback.
  function pressStart() { if (phase === "listening") end(); else begin(); }
  function pressEnd() { if (phase === "listening" && Date.now() - pressAt >= VOICE_HOLD_MS) end(); }
  talk.addEventListener("pointerdown", (e) => { if (e.button === 0) { e.preventDefault(); down = true; talk.focus(); pressStart(); } });
  talk.addEventListener("pointerup", () => { down = false; pressEnd(); });
  talk.addEventListener("pointercancel", () => { down = false; });
  talk.addEventListener("keydown", (e) => { if ((e.key === " " || e.key === "Enter") && !e.repeat) { e.preventDefault(); down = true; pressStart(); } });
  talk.addEventListener("keyup", (e) => { if (e.key === " " || e.key === "Enter") { down = false; pressEnd(); } });
  // A click with no pointer or key behind it comes from assistive technology.
  talk.addEventListener("click", (e) => { if (e.detail === 0 && !e.pointerType) { if (phase === "listening") end(); else begin(); } });

  // speech speaks the sentence chunks of a reply (a "speech" event).
  function speech(data) {
    if (!on || !cfg || !cfg.tts || !data || !Array.isArray(data.chunks)) return;
    Speaker.add(data.chunks.slice(0, 12), "live", (e) => env.problem("Could not speak the reply: " + e.message));
  }

  // cancelSpeech silences the speaker.
  function cancelSpeech() { Speaker.stop(); }

  // follow keeps the voice state in step with the speaker.
  const unfollow = Speaker.subscribe((s, k) => {
    if (!on) return;
    if (s === "speaking" && k === "live") setPhase("speaking");
    else if (s === "idle" && phase === "speaking") setPhase(env.running() ? "thinking" : "idle");
  });

  // settle leaves the speaking state once nothing is left to say.
  function settle() {
    if (!on || Speaker.busy() || phase === "listening" || phase === "transcribing") return;
    setPhase(env.running() ? "thinking" : "idle");
  }

  return {
    toggle, bar,
    active: () => on,
    // runState is called when the reply starts or ends.
    runState(state) { if (on && phase === "thinking" && state !== "running") settle(); },
    speech,
    // restore turns voice mode back on after the chat screen was rebuilt (for example
    // when a first message creates the chat), without stealing focus on failure.
    restore() { if (sessionStorage.getItem("falco.voice") === "1") enter(); },
    // destroy releases everything when the chat screen closes.
    destroy() { if (on) { cancelSpeech(); if (rec) rec.cancel(); } on = false; wave.stop(); unfollow(); },
  };
}
