// This file holds the adapter's Client: it prepares a plugin call, runs it
// through the plugin engine and validates the answer. It also provides the
// pre-save capability Test and the stream-callback context helper.
package inference

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/redact"
)

// Limits applied to every call, on top of the engine's own hard limits. Text
// deltas are batched by the plugin, so the event count stays far below these.
const (
	maxStreamEvents     = 16384
	maxStreamEventBytes = 64 << 10
	maxStreamTotalBytes = 4 << 20
)

// Limits for a call that asks for image or audio output. Only such calls get
// them, and only on the media engine (see WithMediaEngine); every other call
// keeps the defaults above. The reply carries base64 media, about a third
// larger than the file, so the output, the HTTP read and the script's memory
// all need room for it: 16 MiB of output holds one 8 MiB artifact (11 MiB of
// base64) with space for text and a few small ones. The script keeps a few
// copies of the text while it parses, hence 48 MiB of script memory inside the
// media engine's 64 MiB ceiling.
const (
	mediaMaxOutputBytes = 16 << 20
	mediaMaxHTTPBytes   = 24 << 20
	mediaJSMemoryBytes  = 48 << 20
	// mediaMemoryPages is the WASM memory ceiling (64 KiB pages, 64 MiB) the
	// media engine is built with; NewMediaEngine pairs it with the limits
	// above by construction.
	mediaMemoryPages = 1024
)

// NewMediaEngine returns the lazy plugin engine for calls that ask for image
// or audio output, built with the memory ceiling those calls need. Building
// it here keeps the page count paired with the media limits by construction
// instead of by comment: an engine built with fewer pages would refuse every
// media call when its limits are validated.
func NewMediaEngine() pluginrt.Engine {
	return pluginrt.NewLazyEngine(func(context.Context) (pluginrt.Engine, error) {
		return pluginrt.NewWazeroEngine(context.Background(), pluginrt.WazeroConfig{MemoryPages: mediaMemoryPages})
	})
}

type streamKey struct{}

// WithStream returns a context whose chat calls pass each validated stream
// event (text or reasoning delta) to fn. fn runs on the plugin call's
// goroutine, so it must return quickly. Without it, events are still
// validated but not delivered.
func WithStream(ctx context.Context, fn func(Event)) context.Context {
	return context.WithValue(ctx, streamKey{}, fn)
}

type effortKey struct{}

// WithReasoningEffort returns a context whose conversation calls ask the model
// to think at the given effort (low, medium or high) for that call only. It is
// best effort: it is sent only when the plugin declares reasoning support and
// the provider has not refused it, and a refusal never fails the call.
func WithReasoningEffort(ctx context.Context, effort string) context.Context {
	return context.WithValue(ctx, effortKey{}, effort)
}

// ReasoningEffort returns the effort set by WithReasoningEffort, or "".
func ReasoningEffort(ctx context.Context) string {
	e, _ := ctx.Value(effortKey{}).(string)
	return e
}

// streamFrom returns the callback set by WithStream, or nil.
func streamFrom(ctx context.Context) func(Event) {
	fn, _ := ctx.Value(streamKey{}).(func(Event))
	return fn
}

// Client talks to one inference plugin instance. It is safe for concurrent use.
type Client struct {
	plugins    *plugins.Store
	engine     pluginrt.Engine
	instanceID string
	registry   *pluginrt.RequestRegistry
	timeout    time.Duration
	logger     pluginrt.Logger
	// media runs calls that ask for image or audio output. Nil means such
	// calls are refused, so the larger limits can never apply by accident.
	media pluginrt.Engine
}

// Option customizes a Client.
type Option func(*Client)

// WithRegistry shares one request-ID registry between clients.
func WithRegistry(r *pluginrt.RequestRegistry) Option {
	return func(c *Client) {
		if r != nil {
			c.registry = r
		}
	}
}

// WithTimeout sets the wall-clock limit per plugin call (at most pluginrt.MaxTimeout).
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 && d <= pluginrt.MaxTimeout {
			c.timeout = d
		}
	}
}

// WithLogger receives the plugin's redacted log lines.
func WithLogger(l pluginrt.Logger) Option {
	return func(c *Client) { c.logger = l }
}

// WithMediaEngine sets the plugin engine used for calls that ask for image or
// audio output. It must be built with a larger memory ceiling than the normal
// engine (see mediaJSMemoryBytes); without it such calls fail as unsupported.
func WithMediaEngine(e pluginrt.Engine) Option {
	return func(c *Client) { c.media = e }
}

// NewClient creates a client for one plugin instance. Nothing is contacted
// until a method is called, so configuration changes apply on the next call.
func NewClient(store *plugins.Store, engine pluginrt.Engine, instanceID string, opts ...Option) (*Client, error) {
	if store == nil || engine == nil || strings.TrimSpace(instanceID) == "" {
		return nil, errors.New("inference: store, engine and instance ID are required")
	}
	c := &Client{
		plugins: store, engine: engine, instanceID: instanceID,
		registry: pluginrt.NewRequestRegistry(), timeout: DefaultTimeout,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// InstanceID returns the plugin instance this client talks to.
func (c *Client) InstanceID() string { return c.instanceID }

// prepared holds everything one call needs, read fresh from the stores.
type prepared struct {
	call     pluginrt.Call
	settings map[string]any
	secrets  []string
	meta     *pluginmeta.Metadata
}

// prepare loads the instance, checks it is an approved inference plugin and
// builds the permission-checked call template.
func (c *Client) prepare(ctx context.Context) (*prepared, error) {
	inst, err := c.plugins.GetInstance(ctx, c.instanceID)
	if err != nil {
		return nil, fmt.Errorf("inference: load instance: %w", err)
	}
	plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return nil, fmt.Errorf("inference: load plugin: %w", err)
	}
	if plugin.Adapter != "inference" {
		return nil, ErrNotInference
	}
	call, settings, err := c.plugins.RuntimeConfig(ctx, c.instanceID)
	if err != nil {
		return nil, fmt.Errorf("inference: %w", err)
	}
	names := make([]string, 0, len(call.Secrets))
	for name := range call.Secrets {
		names = append(names, name)
	}
	slices.Sort(names)
	return &prepared{call: call, settings: settings, secrets: names, meta: &plugin.Meta}, nil
}

// LacksMediaOutput reports whether the instance's pinned plugin declares
// neither image_output nor audio_output (an old version). Errors count as "no".
func (c *Client) LacksMediaOutput(ctx context.Context) bool {
	p, err := c.prepare(ctx)
	if err != nil {
		return false
	}
	return !hasDeclared(p.meta.Capabilities, "image_output") && !hasDeclared(p.meta.Capabilities, "audio_output")
}

// HasVision reports whether the instance's pinned plugin declares the vision
// capability. Errors count as "no".
func (c *Client) HasVision(ctx context.Context) bool {
	p, err := c.prepare(ctx)
	return err == nil && hasDeclared(p.meta.Capabilities, "vision")
}

// pluginInput is what the plugin receives: the neutral request plus the
// non-secret settings and the names (never values) of configured secrets.
type pluginInput struct {
	Settings          map[string]any `json:"settings"`
	ConfiguredSecrets []string       `json:"configured_secrets"`
	*Request
}

// run executes one operation and returns the raw output.
func (c *Client) run(ctx context.Context, p *prepared, op string, request any, onEmit func(json.RawMessage) error) ([]byte, error) {
	return c.runWith(ctx, c.engine, false, p, op, request, onEmit)
}

// runWith is run on a chosen engine. With media set the larger media limits apply.
func (c *Client) runWith(ctx context.Context, engine pluginrt.Engine, media bool, p *prepared, op string, request any, onEmit func(json.RawMessage) error) ([]byte, error) {
	call := p.call
	call.Operation = op
	call.Request = request
	call.Registry = c.registry
	call.Logger = c.logger
	call.OnEmit = onEmit
	call.Limits = pluginrt.Limits{
		Timeout:             c.timeout,
		MaxStreamEvents:     maxStreamEvents,
		MaxStreamEventBytes: maxStreamEventBytes,
		MaxStreamTotalBytes: maxStreamTotalBytes,
	}
	if media {
		call.Limits.JSMemoryBytes = mediaJSMemoryBytes
		call.Limits.MaxOutputBytes = mediaMaxOutputBytes
		call.Limits.MaxStreamHTTPBytes = mediaMaxHTTPBytes
	}
	resp, err := engine.Call(ctx, call)
	if err != nil {
		return nil, mapCallError(err, call.Redactor)
	}
	return resp.Output, nil
}

// callError is a plugin failure whose text has been scrubbed of known secrets.
type callError struct {
	text string
	err  error
}

// Error returns the redacted text.
func (e *callError) Error() string { return e.text }

// Unwrap exposes the original sentinel (for example pluginrt.ErrTimeout) to errors.Is.
func (e *callError) Unwrap() error { return e.err }

// mapCallError redacts a runtime error and turns a missing operation into ErrUnsupported.
func mapCallError(err error, r *redact.Redactor) error {
	if strings.Contains(err.Error(), "plugin operation is missing") {
		return fmt.Errorf("%w: plugin does not implement this operation", ErrUnsupported)
	}
	return &callError{text: "inference: plugin call failed: " + redactText(r, err.Error(), 1024), err: err}
}

// redactText removes known secrets from text and bounds its length. If
// redaction fails it returns a fixed marker instead of the text.
func redactText(r *redact.Redactor, text string, max int) string {
	if r != nil {
		out, err := r.Redact(text)
		if err != nil {
			return "[message withheld: redaction failed]"
		}
		text = out
	}
	if len(text) > max {
		text = strings.ToValidUTF8(text[:max], "")
	}
	return text
}

// newCallID makes an ID for a tool call the provider did not identify.
func newCallID() string {
	raw := make([]byte, 8)
	_, _ = rand.Read(raw)
	return "falco-call-" + hex.EncodeToString(raw)
}

// Chat sends one chat turn and returns the validated response. A failure the
// plugin reports is returned as *Error. Stream events go to the callback set
// with WithStream.
func (c *Client) Chat(ctx context.Context, req Request) (*Response, error) {
	p, err := c.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if err := validateRequest(&req, p.meta); err != nil {
		return nil, err
	}
	input := pluginInput{Settings: p.settings, ConfiguredSecrets: p.secrets, Request: &req}
	encoded, err := json.Marshal(input)
	if err != nil || len(encoded) > MaxRequestBytes {
		return nil, invalidRequest("request exceeds %d bytes", MaxRequestBytes)
	}

	deliver := streamFrom(ctx)
	var emitErr error
	var text, reasoning strings.Builder
	var textEvents, reasoningEvents bool
	onEmit := func(raw json.RawMessage) error {
		if emitErr != nil {
			return emitErr
		}
		ev, err := parseEvent(raw)
		if err == nil && !req.Stream {
			err = invalidResponse("stream event on a non-streaming request")
		}
		if err == nil {
			target, seen := &text, &textEvents
			if ev.Type == EventReasoning {
				target, seen = &reasoning, &reasoningEvents
			}
			if target.Len()+len(ev.Delta) > MaxContentBytes {
				err = invalidResponse("streamed text exceeds %d bytes", MaxContentBytes)
			} else {
				target.WriteString(ev.Delta)
				*seen = true
			}
		}
		if err != nil {
			emitErr = err
			return err
		}
		if deliver != nil {
			deliver(ev)
		}
		return nil
	}

	var output []byte
	if req.asksForMedia() {
		if c.media == nil {
			return nil, unsupported("a media engine (image and audio output is not set up)")
		}
		output, err = c.runWith(ctx, c.media, true, p, "chat", input, onEmit)
	} else {
		output, err = c.run(ctx, p, "chat", input, onEmit)
	}
	if emitErr != nil {
		return nil, emitErr
	}
	if err != nil {
		return nil, err
	}
	resp, err := parseChat(output, &req, newCallID)
	var perr *Error
	if errors.As(err, &perr) {
		perr.Message = redactText(p.call.Redactor, perr.Message, MaxErrorMessageBytes)
		return nil, perr
	}
	if err != nil {
		return nil, err
	}
	// What the user watched arrive must be what the core is handed.
	if (textEvents && text.String() != resp.Message.Content) ||
		(reasoningEvents && reasoning.String() != resp.Message.Reasoning) {
		return nil, invalidResponse("streamed text does not match the final message")
	}
	return resp, nil
}

// ListModels asks the plugin for the models its endpoint offers.
func (c *Client) ListModels(ctx context.Context) ([]Model, error) {
	return c.modelList(ctx, "list_models", false)
}

// ReferenceModels asks the plugin for its public list of well-known models. It
// fails unless the plugin's metadata declares reference_models.
func (c *Client) ReferenceModels(ctx context.Context) ([]Model, error) {
	return c.modelList(ctx, "reference_models", true)
}

// modelList runs one model-listing operation and validates its output.
func (c *Client) modelList(ctx context.Context, op string, reference bool) ([]Model, error) {
	p, err := c.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if reference && !p.meta.ReferenceModels {
		return nil, ErrUnsupported
	}
	input := struct {
		Settings          map[string]any `json:"settings"`
		ConfiguredSecrets []string       `json:"configured_secrets"`
	}{p.settings, p.secrets}
	output, err := c.run(ctx, p, op, input, nil)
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

// TestOptions chooses how Test exercises a model. They should match the
// configuration the user is about to save.
type TestOptions struct {
	Stream          bool
	Options         json.RawMessage
	Reasoning       *Reasoning
	MaxOutputTokens int
	// TextOnly skips the tool-call check, for one-shot workers that never use tools.
	TextOnly bool
}

// CheckResult is the outcome of one capability check.
type CheckResult struct {
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// TestResult says which capability checks passed. OK is true only when both did.
type TestResult struct {
	Text     CheckResult `json:"text"`
	ToolCall CheckResult `json:"tool_call"`
	OK       bool        `json:"ok"`
}

// Test is the pre-save capability check: a small text request and a small
// tool-call request against the named model. Provider and model failures are
// reported in the result; an error is returned only when no check could run
// (unapproved or misconfigured instance) or ctx ended.
func (c *Client) Test(ctx context.Context, model string, opts TestOptions) (TestResult, error) {
	if _, err := c.prepare(ctx); err != nil {
		return TestResult{}, err
	}
	max := opts.MaxOutputTokens
	if max == 0 {
		max = 1024
	}
	base := Request{Model: model, MaxOutputTokens: max, Stream: opts.Stream, Options: opts.Options, Reasoning: opts.Reasoning}

	textReq := base
	textReq.Messages = []Message{{Role: RoleUser, Content: "Reply with the single word OK."}}
	var res TestResult
	res.Text = c.check(ctx, textReq, func(r *Response) string {
		if strings.TrimSpace(r.Message.Content) == "" || len(r.Message.ToolCalls) > 0 {
			return "the model returned no text"
		}
		return ""
	})

	if opts.TextOnly {
		res.ToolCall = CheckResult{Passed: true, Detail: "not needed for a one-shot worker"}
		res.OK = res.Text.Passed
		return res, ctx.Err()
	}
	toolReq := base
	toolReq.Messages = []Message{{Role: RoleUser, Content: `Call the function "echo" with the argument text set to "ping". Do not answer in text.`}}
	toolReq.Tools = []Tool{{
		Name: "echo", Description: "Returns its input.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`),
	}}
	res.ToolCall = c.check(ctx, toolReq, func(r *Response) string {
		if len(r.Message.ToolCalls) != 1 || r.Message.ToolCalls[0].Name != "echo" {
			return "the model did not call the offered function"
		}
		return ""
	})
	if err := ctx.Err(); err != nil {
		return res, err
	}
	res.OK = res.Text.Passed && res.ToolCall.Passed
	return res, nil
}

// check runs one request and judges the response with verdict ("" means pass).
func (c *Client) check(ctx context.Context, req Request, verdict func(*Response) string) CheckResult {
	resp, err := c.Chat(ctx, req)
	if err != nil {
		return CheckResult{Detail: err.Error()}
	}
	if detail := verdict(resp); detail != "" {
		return CheckResult{Detail: detail}
	}
	return CheckResult{Passed: true}
}
