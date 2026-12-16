// This file holds the two web endpoints of remote voice plugins: saving a
// plugin's key, settings and consent, and speaking one short text through it.
// The speak endpoint is the only place text leaves for an online voice
// service, so it redacts the text again, caps its size and the number of
// parallel requests, and sends nothing unless the user has agreed (the voice
// package checks that). The audio is streamed back as raw 16-bit mono PCM.
package web

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"falco/internal/voice"
)

// maxSpeakText bounds one speak request, in bytes of text.
const maxSpeakText = 2000

// speakSlots limits how many speak requests run at the same time.
var speakSlots = make(chan struct{}, 2)

// remoteRoutes registers the remote voice endpoints.
func (s *Server) remoteRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/voice/speak", s.speakVoice)
	m.HandleFunc("PUT /api/voice/plugins/{id}/remote", s.putRemoteVoice)
	m.HandleFunc("GET /api/voice/plugins/{id}/voices", s.listRemoteVoices)
}

// listRemoteVoices returns the voices of the user's account at an online
// service, optionally filtered by ?search=. Only the key and that search word
// leave this computer.
func (s *Server) listRemoteVoices(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	list, err := s.d.Voice.Client.ListVoices(r.Context(), r.PathValue("id"), r.URL.Query().Get("search"))
	var se *voice.SpeakError
	if err != nil {
		log.Printf("voice: listing voices for %q failed: %v", r.PathValue("id"), err)
	}
	switch {
	case err == nil:
		s.json(w, http.StatusOK, map[string]any{"voices": list})
	case errors.Is(err, voice.ErrNotReady):
		s.fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, voice.ErrNotRemote):
		s.fail(w, http.StatusBadRequest, "that voice does not have an online voice list")
	case errors.As(err, &se) && se.Code == "rate_limited":
		s.fail(w, http.StatusTooManyRequests, se.Message)
	case errors.As(err, &se):
		s.fail(w, http.StatusBadGateway, se.Message)
	default:
		s.fail(w, http.StatusBadGateway, shortError(err))
	}
}

// putRemoteVoice saves a remote plugin's settings, key and consent. A key or
// setting that is left empty stays as it was; "clear" names keys to remove.
// The key is write-only: no response ever contains it.
func (s *Server) putRemoteVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in struct {
		Values  map[string]string `json:"values"`
		Clear   []string          `json:"clear"`
		Consent bool              `json:"consent"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	err := s.d.Voice.SaveRemote(r.Context(), r.PathValue("id"), in.Values, in.Clear, in.Consent)
	switch {
	case err == nil:
		s.getVoice(w, r)
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin is not installed")
	default:
		s.fail(w, http.StatusBadRequest, shortError(err))
	}
}

// speakVoice makes audio for one short text with the chosen remote voice and
// streams it back. Failures before the first audio return a JSON error; a
// failure after audio has started closes the connection, so the page cannot
// mistake a cut-off sentence for a finished one.
func (s *Server) speakVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in struct {
		Text string `json:"text"`
		// Plugin, Voice and Speed are optional: they let the settings page
		// try a choice before it is saved. Each is checked below.
		Plugin string  `json:"plugin"`
		Voice  string  `json:"voice"`
		Speed  float64 `json:"speed"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Text) == "" || len(in.Text) > maxSpeakText {
		s.fail(w, http.StatusBadRequest, "the text is empty or too long")
		return
	}
	prefs, err := s.d.Voice.Prefs.Get(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the voice settings")
		return
	}
	if in.Plugin != "" {
		prefs.TTSPlugin = in.Plugin
		if in.Voice == "" {
			prefs.TTSVoice = ""
		}
	}
	p, err := s.d.Voice.Client.Plugin(r.Context(), prefs.TTSPlugin, "tts")
	if err != nil || p.Meta.Voice.Runtime != "remote" {
		s.fail(w, http.StatusConflict, "the chosen voice does not run online")
		return
	}
	if in.Voice != "" {
		prefs.TTSVoice = in.Voice
	}
	if prefs.TTSVoice == "" && len(p.Meta.Voice.Voices) > 0 {
		prefs.TTSVoice = p.Meta.Voice.Voices[0].ID
	}
	if in.Speed != 0 {
		prefs.Speed = in.Speed
	}
	if !p.Meta.Voice.Allows(prefs.TTSVoice) || !(prefs.Speed >= voice.MinSpeed && prefs.Speed <= voice.MaxSpeed) {
		s.fail(w, http.StatusBadRequest, "unknown voice or speed out of range")
		return
	}
	text := s.redact(in.Text)
	if text == withheld {
		s.fail(w, http.StatusServiceUnavailable, "the text could not be checked for private data, so it was not sent")
		return
	}
	select {
	case speakSlots <- struct{}{}:
		defer func() { <-speakSlots }()
	default:
		s.fail(w, http.StatusTooManyRequests, "too many voice requests at once")
		return
	}
	flusher, _ := w.(http.Flusher)
	started := false
	err = s.d.Voice.Client.Speak(r.Context(), prefs.TTSPlugin, prefs.TTSVoice, prefs.Speed, text, func(pcm []byte) error {
		if !started {
			started = true
			h := w.Header()
			h.Set("Content-Type", "application/octet-stream")
			h.Set("Cache-Control", "no-store")
			h.Set("X-Sample-Rate", strconv.Itoa(p.Meta.Voice.SampleRate))
			w.WriteHeader(http.StatusOK)
		}
		if _, err := w.Write(pcm); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if err == nil {
		return
	}
	if started {
		panic(http.ErrAbortHandler)
	}
	var se *voice.SpeakError
	switch {
	case errors.Is(err, voice.ErrNotReady):
		s.fail(w, http.StatusConflict, err.Error())
	case errors.As(err, &se) && se.Code == "rate_limited":
		s.fail(w, http.StatusTooManyRequests, se.Message)
	case errors.As(err, &se):
		s.fail(w, http.StatusBadGateway, se.Message)
	default:
		s.fail(w, http.StatusBadGateway, shortError(err))
	}
}

// shortError returns an error's text cut to 240 characters.
func shortError(err error) string {
	if r := []rune(err.Error()); len(r) > 240 {
		return string(r[:240])
	}
	return err.Error()
}
