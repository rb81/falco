// This file holds the model capability test: the shared request checks and
// the endpoint that tries a model before any choice is saved.

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"falco/internal/appconfig"
	"falco/internal/inference"
)

// modelIn is the body of a model test or save request.
type modelIn struct {
	InstanceID   string   `json:"instance_id"`
	Model        string   `json:"model"`
	Stream       *bool    `json:"stream"`
	Capabilities []string `json:"capabilities"`
	// Inputs are the input types the worker takes: image and audio (text is always on).
	Inputs    []string        `json:"inputs"`
	SortOrder int             `json:"sort_order"`
	Mode      string          `json:"mode"`
	Notes     string          `json:"notes"`
	Structured string         `json:"structured"`
	// Options carries provider-specific per-request settings for the preset,
	// for example the voice an audio preset speaks with. It is checked against
	// the plugin's declared option schema before saving.
	Options json.RawMessage `json:"options,omitempty"`
	// Force saves a worker preset although the test was refused for billing reasons.
	Force bool `json:"force"`
	// SkipTest saves a worker preset without running the capability test, for
	// slow models (such as deep research) that cannot finish a quick check.
	SkipTest bool `json:"skip_test"`
}

// check validates the fields every model request needs.
func (s *Server) check(w http.ResponseWriter, r *http.Request, in *modelIn) (stream bool, ok bool) {
	model, good := cleanText(in.Model, maxModelBytes)
	if !good || in.InstanceID == "" {
		s.fail(w, http.StatusBadRequest, "choose a provider and enter a model name")
		return false, false
	}
	in.Model = model
	if _, err := s.instanceOf(r.Context(), in.InstanceID, "inference"); err != nil {
		s.fail(w, http.StatusBadRequest, "unknown provider")
		return false, false
	}
	return in.Stream == nil || *in.Stream, true
}

// runTest runs the text and tool-call check, limited to a few at once.
func (s *Server) runTest(ctx context.Context, instanceID, model string, stream, textOnly bool) (inference.TestResult, error) {
	select {
	case s.tests <- struct{}{}:
		defer func() { <-s.tests }()
	default:
		return inference.TestResult{}, errors.New("another model test is running; try again in a moment")
	}
	client, err := s.d.Resolver.Client(instanceID)
	if err != nil {
		return inference.TestResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	return client.Test(ctx, model, inference.TestOptions{Stream: stream, TextOnly: textOnly})
}

// testReply writes a test outcome; ok is false when the choice must not be saved.
func (s *Server) testReply(w http.ResponseWriter, r *http.Request, instanceID, model string, res inference.TestResult, err error, force bool) bool {
	if err != nil {
		s.json(w, http.StatusUnprocessableEntity, map[string]any{"error": "the test could not run: " + s.errText(err), "saved": false})
		return false
	}
	res.Text.Detail = s.redact(res.Text.Detail)
	res.ToolCall.Detail = s.redact(res.ToolCall.Detail)
	if !res.OK {
		// A billing refusal says nothing about the model, so a worker preset may
		// be saved anyway (force) as long as the tool check did not fail.
		billing := billingFailure(res.Text.Detail) && res.ToolCall.Passed
		if force && billing {
			return true
		}
		s.json(w, http.StatusUnprocessableEntity, map[string]any{"error": "the model failed the capability test, so it was not saved", "test": res,
			"hint": s.testHint(r.Context(), instanceID, model, res), "can_save_anyway": billing, "saved": false})
		return false
	}
	return true
}

// billingFailure reports whether a test failure was the provider refusing on
// spending or credit grounds rather than the model misbehaving.
func billingFailure(detail string) bool {
	d := strings.ToLower(detail)
	for _, word := range []string{"spend limit", "credit", "insufficient", "quota", "payment", "billing"} {
		if strings.Contains(d, word) {
			return true
		}
	}
	return false
}

// testHint explains a failed capability test in plain words, using what
// the reference model list says about the model and the provider's own wording. It
// returns an empty string when it has nothing useful to add.
func (s *Server) testHint(ctx context.Context, instanceID, model string, res inference.TestResult) string {
	var hints []string
	list, _ := s.catalogList(ctx)
	if f := describe(inference.ProviderModels(ctx, s.d.Config, instanceID), list, model).Features; f != nil && !f.Tools && !res.ToolCall.Passed {
		hints = append(hints, "This model is listed without tool support. Falco's agent and workers need tools, so it cannot be the agent. It can still be added under Worker models as a one-shot worker, which makes a single request with no tools.")
	}
	text := strings.ToLower(res.Text.Detail)
	switch {
	case strings.Contains(text, "spend limit"):
		hints = append(hints, "The provider reports a spending limit, which this test request cannot cause by itself (it is a short plain-text prompt). Models that charge for each search may reserve their maximum cost up front, so check every limit your provider applies (key, workspace and any guardrail budgets), not only account credit. You can also save the preset without this check.")
	case billingFailure(text):
		hints = append(hints, "The provider refused the request over credit or billing. Add credit or use another key. You can also save the preset without this check.")
	}
	return strings.Join(hints, " ")
}

// testModelEndpoint runs the capability test without saving anything.
func (s *Server) testModelEndpoint(w http.ResponseWriter, r *http.Request) {
	var in modelIn
	if !s.readJSON(w, r, &in) {
		return
	}
	stream, ok := s.check(w, r, &in)
	if !ok {
		return
	}
	res, err := s.runTest(r.Context(), in.InstanceID, in.Model, stream, in.Mode == appconfig.ModeOneShot)
	if err != nil {
		s.testReply(w, r, in.InstanceID, in.Model, res, err, false)
		return
	}
	res.Text.Detail = s.redact(res.Text.Detail)
	res.ToolCall.Detail = s.redact(res.ToolCall.Detail)
	s.json(w, http.StatusOK, map[string]any{"test": res})
}
