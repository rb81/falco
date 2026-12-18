// This file adds the embedding operations to the inference adapter. A plugin
// that declares the "embeddings" capability can turn texts into vectors and
// list its embedding models. Like every other call, they go through the
// adapter's fixed rules: the request is checked before it is sent, the answer
// is checked before it is used, and errors are redacted. The adapter does not
// know which plugin or vendor answers.
package inference

import (
	"context"
	"errors"
	"math"
)

// Bounds for one embed call. They keep the request and the answer well inside
// the plugin runtime's body limits (1 MiB for the provider call).
const (
	// MaxEmbedInputs is the most texts in one call.
	MaxEmbedInputs = 8
	// MaxEmbedInputBytes bounds one text.
	MaxEmbedInputBytes = 12000
	// MaxEmbedDims is the largest vector size accepted.
	MaxEmbedDims = 4096
)

// HasEmbeddings reports whether the instance's pinned plugin declares the
// embeddings capability. Errors count as "no".
func (c *Client) HasEmbeddings(ctx context.Context) bool {
	p, err := c.prepare(ctx)
	return err == nil && hasDeclared(p.meta.Capabilities, "embeddings")
}

// prepareEmbeddings is prepare plus the capability check.
func (c *Client) prepareEmbeddings(ctx context.Context) (*prepared, error) {
	p, err := c.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if !hasDeclared(p.meta.Capabilities, "embeddings") {
		return nil, unsupported("embeddings")
	}
	return p, nil
}

// ListEmbeddingModels asks the plugin for the models that can create embeddings.
func (c *Client) ListEmbeddingModels(ctx context.Context) ([]Model, error) {
	p, err := c.prepareEmbeddings(ctx)
	if err != nil {
		return nil, err
	}
	input := struct {
		Settings          map[string]any `json:"settings"`
		ConfiguredSecrets []string       `json:"configured_secrets"`
	}{p.settings, p.secrets}
	output, err := c.run(ctx, p, "embedding_models", input, nil)
	if err != nil {
		return nil, err
	}
	models, err := parseModels(output)
	var perr *Error
	if errors.As(err, &perr) {
		perr.Message = redactText(p.call.Redactor, perr.Message, MaxErrorMessageBytes)
		return nil, perr
	}
	return models, err
}

// Embed turns texts into vectors, one per text and in the same order. A
// failure the plugin reports is returned as *Error.
func (c *Client) Embed(ctx context.Context, model string, inputs []string) ([][]float32, error) {
	if model == "" || !cleanText(model, MaxModelBytes) {
		return nil, invalidRequest("model is missing or malformed")
	}
	if len(inputs) < 1 || len(inputs) > MaxEmbedInputs {
		return nil, invalidRequest("inputs must hold 1 to %d texts", MaxEmbedInputs)
	}
	for _, in := range inputs {
		if in == "" || !cleanText(in, MaxEmbedInputBytes) {
			return nil, invalidRequest("each text must be non-empty, valid UTF-8 and at most %d bytes", MaxEmbedInputBytes)
		}
	}
	p, err := c.prepareEmbeddings(ctx)
	if err != nil {
		return nil, err
	}
	input := struct {
		Settings          map[string]any `json:"settings"`
		ConfiguredSecrets []string       `json:"configured_secrets"`
		Model             string         `json:"model"`
		Input             []string       `json:"input"`
	}{p.settings, p.secrets, model, inputs}
	output, err := c.run(ctx, p, "embed", input, nil)
	if err != nil {
		return nil, err
	}
	vectors, err := parseEmbeddings(output, len(inputs))
	var perr *Error
	if errors.As(err, &perr) {
		perr.Message = redactText(p.call.Redactor, perr.Message, MaxErrorMessageBytes)
		return nil, perr
	}
	return vectors, err
}

// parseEmbeddings checks an embed output: either an error object or exactly
// want vectors of one shared size with finite numbers.
func parseEmbeddings(output []byte, want int) ([][]float32, error) {
	var wire struct {
		Vectors [][]float64 `json:"vectors"`
		Error   *Error      `json:"error"`
	}
	if err := decodeStrict(output, &wire); err != nil {
		return nil, invalidResponse("not a valid embedding answer: %v", err)
	}
	if wire.Error != nil {
		if wire.Vectors != nil {
			return nil, invalidResponse("error mixed with a result")
		}
		if err := validateError(wire.Error); err != nil {
			return nil, err
		}
		return nil, wire.Error
	}
	if len(wire.Vectors) != want {
		return nil, invalidResponse("expected %d vectors, got %d", want, len(wire.Vectors))
	}
	out := make([][]float32, want)
	for i, v := range wire.Vectors {
		if len(v) < 1 || len(v) > MaxEmbedDims || len(v) != len(wire.Vectors[0]) {
			return nil, invalidResponse("a vector has an unsupported or inconsistent size")
		}
		out[i] = make([]float32, len(v))
		for j, x := range v {
			if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) > math.MaxFloat32 {
				return nil, invalidResponse("a vector holds a number that is not finite")
			}
			out[i][j] = float32(x)
		}
	}
	return out, nil
}
