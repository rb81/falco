// This file holds the voice settings API: the list of voice plugins with their
// download state, the saved choices, queueing and cancelling downloads and
// deleting cached files. The voice-mode flag of a chat message is handled in chat.go.
package web

import (
	"errors"
	"net/http"
	"strings"

	"falco/internal/voice"
)

// voiceRoutes registers the voice settings endpoints.
func (s *Server) voiceRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/voice", s.getVoice)
	m.HandleFunc("POST /api/voice/prepare", s.prepareVoice)
	m.HandleFunc("PUT /api/voice", s.putVoice)
	m.HandleFunc("POST /api/voice/plugins/{id}/download", s.downloadVoice)
	m.HandleFunc("POST /api/voice/plugins/{id}/cancel", s.cancelVoiceDownload)
	m.HandleFunc("DELETE /api/voice/plugins/{id}/files", s.deleteVoiceFiles)
	m.HandleFunc("PUT /api/voice/plugins/{id}/engine", s.putVoiceEngine)
	// Engine-explicit variants manage one engine of a multi-engine plugin
	// regardless of which engine is selected; the plugin-level routes above
	// act on the selected engine.
	m.HandleFunc("POST /api/voice/plugins/{id}/engines/{engine}/download", s.downloadEngineVoice)
	m.HandleFunc("POST /api/voice/plugins/{id}/engines/{engine}/cancel", s.cancelEngineVoiceDownload)
	m.HandleFunc("DELETE /api/voice/plugins/{id}/engines/{engine}/files", s.deleteEngineVoiceFiles)
	s.remoteRoutes(m)
}

// getVoice reports whether voice is available, the saved choices and every
// voice plugin with its sources and download state.
func (s *Server) getVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.json(w, http.StatusOK, map[string]any{"available": false, "plugins": []any{}})
		return
	}
	prefs, err := s.d.Voice.Prefs.Get(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the voice settings")
		return
	}
	prefs, err = s.d.Voice.NormalizedPrefs(r.Context(), prefs)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the voice settings")
		return
	}
	prefs = s.d.Voice.WithDefaults(r.Context(), prefs)
	list, err := s.d.Voice.Overview(r.Context(), prefs)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list the voice plugins")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"available": true, "prefs": prefs, "plugins": list})
}

// putVoice saves the chosen plugins, voice, speed and source overrides.
func (s *Server) putVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in voice.Prefs
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := s.d.Voice.SavePrefs(r.Context(), in); err != nil {
		s.fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.getVoice(w, r)
}

// putVoiceEngine saves the engine choice of a multi-engine plugin on its
// instance, and clears a saved voice the new engine does not offer.
func (s *Server) putVoiceEngine(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in struct {
		Engine string `json:"engine"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	err := s.d.Voice.SetEngine(r.Context(), r.PathValue("id"), in.Engine)
	switch {
	case err == nil:
		s.getVoice(w, r)
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin is not installed")
	case errors.Is(err, voice.ErrBadPrefs):
		s.fail(w, http.StatusBadRequest, err.Error())
	default:
		s.fail(w, http.StatusInternalServerError, "could not save the engine choice")
	}
}

// downloadVoice starts a download. Sending the hosts is the user's approval of
// where the files come from; the page showed them first.
func (s *Server) downloadVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in struct {
		ApprovedHosts []string `json:"approved_hosts"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	err := s.d.Voice.StartDownload(r.Context(), r.PathValue("id"), in.ApprovedHosts)
	switch {
	case err == nil:
		s.json(w, http.StatusAccepted, map[string]bool{"started": true})
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin is not installed")
	case errors.Is(err, voice.ErrNotConfigured):
		s.fail(w, http.StatusConflict, "pick an engine in Settings first")
	case errors.Is(err, voice.ErrNotApproved):
		s.fail(w, http.StatusConflict, "approve the download hosts shown on the page first")
	case errors.Is(err, voice.ErrQueueFull):
		s.fail(w, http.StatusConflict, "the download queue is full; wait for a download to finish or cancel one")
	case errors.Is(err, voice.ErrBusy):
		s.fail(w, http.StatusConflict, "voice downloads are stopping")
	default:
		s.fail(w, http.StatusBadRequest, err.Error())
	}
}

// cancelVoiceDownload takes a model out of the download queue or stops its
// running download; the partial file is kept for a later resume.
func (s *Server) cancelVoiceDownload(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	err := s.d.Voice.CancelDownload(r.Context(), r.PathValue("id"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin is not installed")
	case errors.Is(err, voice.ErrNotQueued):
		s.fail(w, http.StatusConflict, "that model is not queued or downloading")
	default:
		s.fail(w, http.StatusInternalServerError, "could not cancel the download")
	}
}

// deleteVoiceFiles removes a plugin's cached model files.
func (s *Server) deleteVoiceFiles(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	err := s.d.Voice.DeleteFiles(r.Context(), r.PathValue("id"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin is not installed")
	case errors.Is(err, voice.ErrBusy):
		s.fail(w, http.StatusConflict, "cancel the download first")
	default:
		s.fail(w, http.StatusInternalServerError, "could not delete the files")
	}
}

// downloadEngineVoice starts one named engine's download, whatever engine is
// selected. Sending the hosts is the user's approval of where the files come
// from; the page showed them first.
func (s *Server) downloadEngineVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in struct {
		ApprovedHosts []string `json:"approved_hosts"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	err := s.d.Voice.StartEngineDownload(r.Context(), r.PathValue("id"), r.PathValue("engine"), in.ApprovedHosts)
	switch {
	case err == nil:
		s.json(w, http.StatusAccepted, map[string]bool{"started": true})
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin or engine is not installed")
	case errors.Is(err, voice.ErrNotApproved):
		s.fail(w, http.StatusConflict, "approve the download hosts shown on the page first")
	case errors.Is(err, voice.ErrQueueFull):
		s.fail(w, http.StatusConflict, "the download queue is full; wait for a download to finish or cancel one")
	case errors.Is(err, voice.ErrBusy):
		s.fail(w, http.StatusConflict, "voice downloads are stopping")
	default:
		s.fail(w, http.StatusBadRequest, err.Error())
	}
}

// cancelEngineVoiceDownload takes one named engine's model out of the queue
// or stops its running download; the partial file is kept for a later resume.
func (s *Server) cancelEngineVoiceDownload(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	err := s.d.Voice.CancelEngineDownload(r.Context(), r.PathValue("id"), r.PathValue("engine"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin or engine is not installed")
	case errors.Is(err, voice.ErrNotQueued):
		s.fail(w, http.StatusConflict, "that model is not queued or downloading")
	default:
		s.fail(w, http.StatusInternalServerError, "could not cancel the download")
	}
}

// deleteEngineVoiceFiles removes one named engine's cached model files.
func (s *Server) deleteEngineVoiceFiles(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	err := s.d.Voice.DeleteEngineFiles(r.Context(), r.PathValue("id"), r.PathValue("engine"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, voice.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that voice plugin or engine is not installed")
	case errors.Is(err, voice.ErrBusy):
		s.fail(w, http.StatusConflict, "cancel the download first")
	default:
		s.fail(w, http.StatusInternalServerError, "could not delete the files")
	}
}

// maxReadAloudBytes bounds the text of one read-aloud request.
const maxReadAloudBytes = 16 << 10

// prepareVoice turns the text of a stored message into sentence chunks for the
// browser to speak (the "read aloud" button). It does the same work as live
// voice replies: redact, then let the chosen voice plugin (or the core default)
// split it. Nothing is stored and no audio is made here.
func (s *Server) prepareVoice(w http.ResponseWriter, r *http.Request) {
	if s.d.Voice == nil {
		s.fail(w, http.StatusNotFound, "voice is not available")
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Text) == "" || len(in.Text) > maxReadAloudBytes {
		s.fail(w, http.StatusBadRequest, "the text is empty or too long to read aloud")
		return
	}
	prefs, err := s.d.Voice.Prefs.Get(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the voice settings")
		return
	}
	chunks, _ := s.d.Voice.Client.Prepare(r.Context(), prefs.TTSPlugin, s.redact(in.Text))
	s.json(w, http.StatusOK, map[string]any{"chunks": chunks})
}
