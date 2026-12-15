// Tests for matching a model name to the OpenRouter list and reporting what
// that list says the model can do.
package web

import (
	"context"
	"strings"
	"testing"

	"falco/internal/inference"
)

// TestDescribeReportsFeatures checks that features appear only when the list
// gave information, and that "unknown" is never reported as "unsupported".
func TestDescribeReportsFeatures(t *testing.T) {
	list := []inference.Model{
		{ID: "vendor/capable", Params: []string{"tools", "structured_outputs"}, Inputs: []string{"text", "image"}},
		{ID: "vendor/plain", Params: []string{"reasoning"}},
		{ID: "vendor/silent"},
	}
	capable := describe(nil, list, "vendor/capable")
	if capable.Features == nil || !capable.Features.Tools || !capable.Features.Structured || !capable.Features.Images {
		t.Fatalf("capable model: %+v", capable.Features)
	}
	if plain := describe(nil, list, "vendor/plain"); plain.Features == nil || plain.Features.Tools {
		t.Fatalf("plain model should be listed without tools: %+v", plain.Features)
	}
	withOut := describe(nil, []inference.Model{{ID: "vendor/art", Outputs: []string{"image", "text"}}}, "vendor/art")
	if len(withOut.Outputs) != 2 || withOut.Features != nil {
		t.Fatalf("outputs must be reported even without feature data: %+v", withOut)
	}
	if silent := describe(nil, list, "vendor/silent"); !silent.Matched || silent.Features != nil {
		t.Fatalf("a model with no feature data must not claim anything: %+v", silent)
	}
}

// TestTestHintExplainsSpendLimit checks the plain-words hint for a provider
// refusal caused by the API key's limit, and that a clean result has none.
func TestTestHintExplainsSpendLimit(t *testing.T) {
	s := &Server{}
	res := inference.TestResult{Text: inference.CheckResult{Detail: "HTTP 400: This API key's spend limit does not cover another call"}}
	if h := s.testHint(context.Background(), "p", "vendor/model", res); !strings.Contains(h, "spending limit") {
		t.Fatalf("hint: %q", h)
	}
	if h := s.testHint(context.Background(), "p", "vendor/model", inference.TestResult{}); h != "" {
		t.Fatalf("unexpected hint: %q", h)
	}
}

// A billing refusal is recognised so the preset can be saved without the check.
func TestBillingFailure(t *testing.T) {
	if !billingFailure("HTTP 400: This API key's spend limit does not cover another call") {
		t.Fatal("spend limit not recognised")
	}
	if billingFailure("HTTP 500: upstream exploded") {
		t.Fatal("ordinary failure treated as billing")
	}
}
