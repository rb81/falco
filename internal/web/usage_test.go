// Tests for matching a model name to the OpenRouter list and reporting what
// that list says the model can do.
package web

import (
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
	capable := describe(list, "vendor/capable")
	if capable.Features == nil || !capable.Features.Tools || !capable.Features.Structured || !capable.Features.Images {
		t.Fatalf("capable model: %+v", capable.Features)
	}
	if plain := describe(list, "vendor/plain"); plain.Features == nil || plain.Features.Tools {
		t.Fatalf("plain model should be listed without tools: %+v", plain.Features)
	}
	if silent := describe(list, "vendor/silent"); !silent.Matched || silent.Features != nil {
		t.Fatalf("a model with no feature data must not claim anything: %+v", silent)
	}
}
