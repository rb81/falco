// This file serves the role and worker-model endpoints: each choice is tested
// first and saved only if the test passes.

package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"falco/internal/appconfig"
	"falco/internal/inference"
)

// putRole tests a model and saves it for a role only if the test passes. A
// failing choice leaves the previous working one in place.
func (s *Server) putRole(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if role != appconfig.RoleOrchestrator && role != appconfig.RoleWorker && role != appconfig.RoleGuardian {
		s.fail(w, http.StatusNotFound, "unknown role")
		return
	}
	var in modelIn
	if !s.readJSON(w, r, &in) {
		return
	}
	stream, ok := s.check(w, r, &in)
	if !ok {
		return
	}
	// The guardian only reads and answers; it never calls tools.
	res, err := s.runTest(r.Context(), in.InstanceID, in.Model, stream, role == appconfig.RoleGuardian)
	if !s.testReply(w, r, in.InstanceID, in.Model, res, err, false) {
		return
	}
	if err := s.d.Config.SetRole(r.Context(), appconfig.RoleModel{Role: role, InstanceID: in.InstanceID, Model: in.Model, Stream: stream}); err != nil {
		s.fail(w, http.StatusBadRequest, "could not save the role")
		return
	}
	s.wakePending(r.Context())
	s.json(w, http.StatusOK, map[string]any{"saved": true, "test": res})
}

// putWorkerModel tests and saves a named worker model preset.
func (s *Server) putWorkerModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !workerModelName.MatchString(name) {
		s.fail(w, http.StatusBadRequest, "the name may use letters, digits, dot, underscore and hyphen (up to 64)")
		return
	}
	var in modelIn
	if !s.readJSON(w, r, &in) {
		return
	}
	if in.Mode != "" && in.Mode != appconfig.ModeAgent && in.Mode != appconfig.ModeOneShot {
		s.fail(w, http.StatusBadRequest, "the mode must be agent or one-shot")
		return
	}
	if in.Structured != "" && in.Structured != appconfig.StructuredAuto && in.Structured != appconfig.StructuredOn && in.Structured != appconfig.StructuredOff {
		s.fail(w, http.StatusBadRequest, "structured must be auto, on or off")
		return
	}
	for i, input := range in.Inputs {
		if (input != "image" && input != "audio") || slices.Contains(in.Inputs[:i], input) {
			s.fail(w, http.StatusBadRequest, "inputs may list image and audio, each at most once; text is always accepted")
			return
		}
	}
	caps := in.Capabilities
	if len(caps) == 0 {
		caps = []string{"text"}
	}
	seen := map[string]bool{}
	media := false
	for _, c := range caps {
		if (c != "text" && c != "image" && c != "audio") || seen[c] {
			s.fail(w, http.StatusBadRequest, "capabilities are the output types text, image and audio, each at most once")
			return
		}
		seen[c] = true
		media = media || c != "text"
	}
	if media && in.Mode != appconfig.ModeOneShot {
		s.fail(w, http.StatusBadRequest, "a worker model that makes images or audio must use the one-shot mode")
		return
	}
	stream, ok := s.check(w, r, &in)
	if !ok {
		return
	}
	// Preset options (for example the voice of an audio preset) must fit the
	// provider plugin's declared option schema, or every worker call would fail.
	if len(in.Options) > 0 {
		inst, err := s.instanceOf(r.Context(), in.InstanceID, "inference")
		if err != nil {
			s.fail(w, http.StatusBadRequest, "unknown provider")
			return
		}
		plugin, err := s.d.Plugins.GetPlugin(r.Context(), inst.PluginID, inst.PluginVersion)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load the provider plugin")
			return
		}
		if err := inference.ValidateOptions(in.Options, &plugin.Meta); err != nil {
			s.fail(w, http.StatusBadRequest, "invalid options: "+s.errText(err))
			return
		}
	}
	var res inference.TestResult
	// The capability test is a text and tool check. For media presets it would
	// either fail on image-only models or create (and bill) a real file, so it is not run.
	if !in.SkipTest && !media {
		var err error
		res, err = s.runTest(r.Context(), in.InstanceID, in.Model, stream, in.Mode == appconfig.ModeOneShot)
		if !s.testReply(w, r, in.InstanceID, in.Model, res, err, in.Force) {
			return
		}
	}
	wm := appconfig.WorkerModel{Name: name, SortOrder: in.SortOrder, InstanceID: in.InstanceID, Model: in.Model, Capabilities: caps, Inputs: in.Inputs, Stream: stream,
		Mode: in.Mode, Notes: strings.TrimSpace(in.Notes), Structured: in.Structured, Options: in.Options}
	if err := s.d.Config.PutWorkerModel(r.Context(), wm); err != nil {
		s.fail(w, http.StatusBadRequest, "could not save the worker model")
		return
	}
	s.wakePending(r.Context())
	s.json(w, http.StatusOK, map[string]any{"saved": true, "test": res})
}

// deleteWorkerModel removes a worker model preset.
func (s *Server) deleteWorkerModel(w http.ResponseWriter, r *http.Request) {
	err := s.d.Config.DeleteWorkerModel(r.Context(), r.PathValue("name"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, appconfig.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, http.StatusInternalServerError, "could not delete")
	}
}

// wakePending asks the waker to retry conversations that were waiting, for
// example because no model was configured yet.
func (s *Server) wakePending(ctx context.Context) {
	if s.d.Waker == nil {
		return
	}
	ids, err := s.d.Loop.PendingConversations(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		s.d.Waker.Wake(id)
	}
}
