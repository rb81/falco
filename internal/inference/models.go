// This file adapts the Client to the two model interfaces the core uses
// (worker runner and orchestrator conversation). It reuses the existing
// Chat Completions codec so protocol rules stay in one place: the codec's
// request JSON is converted to the neutral request, and the neutral response
// is converted back to a Chat Completions reply for the codec to decode.
package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"falco/internal/artifacts"
	"falco/internal/chatcompletions"
	"falco/internal/httpegress"
	"falco/internal/orchestrator"
	"falco/internal/pluginrt"
	"falco/internal/runner"
)

// DefaultMaxOutputTokens is used when a ModelConfig leaves MaxOutputTokens unset.
const DefaultMaxOutputTokens = 16384

// UsageRecord describes the token usage of one successful model call.
type UsageRecord struct {
	InstanceID string
	Model      string
	Stream     bool
	Usage      Usage
}

// ModelConfig is the per-model setting the wrappers send with every call.
type ModelConfig struct {
	Model           string
	Stream          bool
	Options         json.RawMessage
	MaxOutputTokens int
	Reasoning       *Reasoning
	// OneShot makes a worker model send one request with no tools and use the
	// whole reply as its result (for models that cannot call tools).
	OneShot bool
	// SeesImages says the model is known to read pictures. Pictures offered to
	// a model that is not known to read them are left out of the request.
	SeesImages bool
	// OutputModalities lists what the model produces: text, image, audio. A
	// list with image or audio makes the worker a media worker (one-shot, no
	// tools) whose generated files are returned with its text.
	OutputModalities []string
	// Features says which structured-output options this model is known to
	// accept. Unknown models get none, so nothing optional is sent to them.
	Features Features
	// OnUsage, if set, is called after each successful call with the call's
	// context (which can identify the conversation).
	OnUsage func(context.Context, UsageRecord)
	// Context, if set, returns the current date, time and place note. It is
	// called on every request so the time is never stale.
	Context func(context.Context) string
}

// wireRequest mirrors the codec's request JSON, rejecting fields it does not know.
type wireRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		Name      string          `json:"name"`
		ToolCalls []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
		ToolCallID string `json:"tool_call_id"`
	} `json:"messages"`
	Tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      bool            `json:"strict"`
		} `json:"function"`
	} `json:"tools"`
	ToolChoice        string `json:"tool_choice"`
	ParallelToolCalls *bool  `json:"parallel_tool_calls"`
	ResponseFormat    *struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name   string          `json:"name"`
			Strict bool            `json:"strict"`
			Schema json.RawMessage `json:"schema"`
		} `json:"json_schema"`
	} `json:"response_format"`
}

// readContent fills a neutral message from codec content, which is either a
// string or a list of text and image parts.
func readContent(raw json.RawMessage, msg *Message) error {
	trimmed := bytes.TrimSpace(raw)
	switch {
	case len(trimmed) == 0 || string(trimmed) == "null":
		return nil
	case trimmed[0] == '"':
		return json.Unmarshal(trimmed, &msg.Content)
	case trimmed[0] != '[':
		return invalidRequest("message content has an unexpected shape")
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := decodeStrict(trimmed, &parts); err != nil {
		return invalidRequest("message content parts have an unexpected shape")
	}
	var text []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			text = append(text, p.Text)
		case "image_url":
			mime, data, ok := strings.Cut(strings.TrimPrefix(p.ImageURL.URL, "data:"), ";base64,")
			if !strings.HasPrefix(p.ImageURL.URL, "data:") || !ok {
				return invalidRequest("an image must be sent as a base64 data URL")
			}
			msg.Images = append(msg.Images, Image{MIME: mime, Data: data})
		default:
			return invalidRequest("message content part %q is not supported", p.Type)
		}
	}
	msg.Content = strings.Join(text, "\n\n")
	return nil
}

// toNeutral converts codec request JSON into a neutral Request. Settings the
// neutral contract cannot express are rejected rather than dropped.
func toNeutral(data []byte, cfg ModelConfig) (Request, error) {
	var w wireRequest
	if err := decodeStrict(data, &w); err != nil {
		return Request{}, invalidRequest("codec request has an unexpected shape: %v", err)
	}
	if (w.ToolChoice != "" && w.ToolChoice != "auto") || (w.ParallelToolCalls != nil && *w.ParallelToolCalls) {
		return Request{}, fmt.Errorf("%w: tool_choice and parallel_tool_calls cannot be expressed", ErrUnsupported)
	}
	max := cfg.MaxOutputTokens
	if max == 0 {
		max = DefaultMaxOutputTokens
	}
	req := Request{Model: cfg.Model, MaxOutputTokens: max, Stream: cfg.Stream, Options: cfg.Options, Reasoning: cfg.Reasoning, OutputModalities: cfg.OutputModalities}
	for _, m := range w.Messages {
		msg := Message{Role: m.Role, Name: m.Name, ToolCallID: m.ToolCallID}
		if err := readContent(m.Content, &msg); err != nil {
			return Request{}, err
		}
		for _, c := range m.ToolCalls {
			if c.Type != "function" {
				return Request{}, invalidRequest("tool call type %q is not supported", c.Type)
			}
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: c.Function.Arguments})
		}
		req.Messages = append(req.Messages, msg)
	}
	for _, t := range w.Tools {
		if t.Type != "function" {
			return Request{}, invalidRequest("tool type %q is not supported", t.Type)
		}
		schema := t.Function.Parameters
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		req.Tools = append(req.Tools, Tool{Name: t.Function.Name, Description: t.Function.Description, InputSchema: schema, Strict: t.Function.Strict})
	}
	if rf := w.ResponseFormat; rf != nil {
		if rf.Type != "json_schema" {
			return Request{}, invalidRequest("response_format type %q is not supported", rf.Type)
		}
		req.ResponseFormat = &ResponseFormat{Name: rf.JSONSchema.Name, Schema: rf.JSONSchema.Schema, Strict: rf.JSONSchema.Strict}
	}
	return req, nil
}

// toChatCompletion renders a neutral response as the non-streaming Chat
// Completions JSON the codec decoders expect.
func toChatCompletion(r *Response) ([]byte, error) {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type call struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	type message struct {
		Role      string  `json:"role"`
		Content   *string `json:"content"`
		ToolCalls []call  `json:"tool_calls,omitempty"`
	}
	msg := message{Role: "assistant"}
	if r.Message.Content != "" || len(r.Message.ToolCalls) == 0 {
		msg.Content = &r.Message.Content
	}
	for _, c := range r.Message.ToolCalls {
		msg.ToolCalls = append(msg.ToolCalls, call{ID: c.ID, Type: "function", Function: fn{c.Name, c.Arguments}})
	}
	return json.Marshal(map[string]any{
		"object": "chat.completion",
		"choices": []any{map[string]any{
			"index": 0, "finish_reason": r.FinishReason, "message": msg,
		}},
	})
}

// exchange runs one codec request through the client and returns the reply
// in Chat Completions form plus the neutral response (for reasoning).
func exchange(ctx context.Context, c *Client, cfg ModelConfig, request []byte) ([]byte, *Response, error) {
	req, err := toNeutral(request, cfg)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.chatAdapted(ctx, cfg, req)
	if err != nil {
		return nil, nil, err
	}
	if cfg.OnUsage != nil {
		cfg.OnUsage(ctx, UsageRecord{InstanceID: c.instanceID, Model: cfg.Model, Stream: cfg.Stream, Usage: resp.Usage})
	}
	out, err := toChatCompletion(resp)
	return out, resp, err
}

// workerModel implements runner.Model over a Client.
type workerModel struct {
	client *Client
	cfg    ModelConfig
}

// NewWorkerModel returns a runner.Model that sends worker turns to the
// configured model. The worker definition's own model field (a preset name)
// is replaced by cfg.Model before the request is encoded.
func NewWorkerModel(c *Client, cfg ModelConfig) (runner.Model, error) {
	if err := checkModelArgs(c, cfg); err != nil {
		return nil, err
	}
	return &workerModel{client: c, cfg: cfg}, nil
}

// checkModelArgs validates constructor arguments shared by both wrappers.
func checkModelArgs(c *Client, cfg ModelConfig) error {
	if c == nil {
		return errors.New("inference: client is required")
	}
	if cfg.Model == "" {
		return errors.New("inference: model name is required")
	}
	return nil
}

// Next encodes the request, calls the model and decodes the single resulting turn.
func (m *workerModel) Next(ctx context.Context, request runner.Request) (runner.Turn, error) {
	request.Definition.Model = m.cfg.Model
	if m.cfg.Context != nil {
		request.Context = m.cfg.Context(ctx)
	}
	if wantsMedia(m.cfg.OutputModalities) {
		return m.nextMedia(ctx, request)
	}
	encode, decode := chatcompletions.EncodeWorker, func(reply []byte) (runner.Turn, error) {
		return chatcompletions.DecodeWorkerResponse(reply, request.Definition.Tools)
	}
	if m.cfg.OneShot {
		encode, decode = chatcompletions.EncodeWorkerOneShot, chatcompletions.DecodeWorkerOneShotResponse
	}
	encoded, err := encode(request)
	if err != nil {
		return runner.Turn{}, err
	}
	reply, resp, err := exchange(ctx, m.client, m.cfg, encoded)
	if err != nil {
		return runner.Turn{}, m.withMediaHint(ctx, err)
	}
	turn, err := decode(reply)
	if err != nil {
		return runner.Turn{}, m.withMediaHint(ctx, err)
	}
	turn.Reasoning = resp.Message.Reasoning
	return turn, nil
}

// withMediaHint explains a text-only preset's failure when it looks like the
// model answered with an image or audio: an output limit, or an empty or
// oversize text reply. It names the fix (tick Images or Audio in the preset)
// and, when the provider's pinned plugin is too old to ask for media, the
// provider's Update button. Other errors pass through unchanged.
func (m *workerModel) withMediaHint(ctx context.Context, err error) error {
	var perr *Error
	tooLarge := errors.As(err, &perr) && strings.Contains(perr.Message, httpegress.ErrTooLarge.Error())
	if !tooLarge && !errors.Is(err, pluginrt.ErrOutputLimit) && !errors.Is(err, chatcompletions.ErrEmptyReply) {
		return err
	}
	hint := "the model may be returning an image or audio, but this preset only asks for text; tick Images or Audio for the preset under Task model presets"
	if m.client.LacksMediaOutput(ctx) {
		hint += ", and open Settings, Models, Providers and press Update next to the provider (its plugin is too old to request media)"
	}
	return fmt.Errorf("%w (%s)", err, hint)
}

// wantsMedia reports whether a modality list includes image or audio.
func wantsMedia(modalities []string) bool {
	for _, m := range modalities {
		if m == ModalityImage || m == ModalityAudio {
			return true
		}
	}
	return false
}

// nextMedia runs a media worker: one request that asks for image or audio
// output, answered by the model's text plus the files it made. The files go
// back as Completion.Media (never as text). If the provider returned no media,
// the result says so plainly instead of reporting success.
func (m *workerModel) nextMedia(ctx context.Context, request runner.Request) (runner.Turn, error) {
	if !m.cfg.OneShot {
		return runner.Turn{}, errors.New("inference: a worker model that makes images or audio must be a one-shot worker")
	}
	var kinds []string
	for _, k := range m.cfg.OutputModalities {
		if k != ModalityText {
			kinds = append(kinds, k)
		}
	}
	encoded, err := chatcompletions.EncodeWorkerMedia(request, kinds)
	if err != nil {
		return runner.Turn{}, err
	}
	neutral, err := toNeutral(encoded, m.cfg)
	if err != nil {
		return runner.Turn{}, err
	}
	resp, err := m.client.Chat(ctx, neutral)
	if retryableUpstream(err) {
		select {
		case <-ctx.Done():
		case <-time.After(mediaRetryDelay):
			resp, err = m.client.Chat(ctx, neutral)
		}
	}
	if err != nil {
		return runner.Turn{}, mediaCallError(err, m.cfg.OutputModalities)
	}
	if m.cfg.OnUsage != nil {
		m.cfg.OnUsage(ctx, UsageRecord{InstanceID: m.client.instanceID, Model: m.cfg.Model, Stream: m.cfg.Stream, Usage: resp.Usage})
	}
	output, summary, media := mediaCompletion(kinds, request.Definition.Goal, resp.Message)
	return runner.Turn{Reasoning: resp.Message.Reasoning, Complete: &runner.Completion{Output: output, Summary: summary, Media: media}}, nil
}

// mediaRetryDelay is the pause before the one automatic retry of a media call
// that failed with a 502 or 503. Media calls are slow and costly to repeat, so
// only these brief upstream failures are retried, and only once.
var mediaRetryDelay = 3 * time.Second

// retryableUpstream reports whether err is a provider 502 or 503.
func retryableUpstream(err error) bool {
	var perr *Error
	if !errors.As(err, &perr) || !perr.Retryable {
		return false
	}
	return strings.Contains(perr.Message, "HTTP 502") || strings.Contains(perr.Message, "HTTP 503")
}

// mediaCallError adds to a failed media call the modalities that were sent
// (they go to the worker's call log, so a refusal can be diagnosed later) and,
// for a 5xx, says the provider failed upstream and a retry may work.
func mediaCallError(err error, modalities []string) error {
	text := "asked for output types: " + strings.Join(modalities, ", ")
	var perr *Error
	if errors.As(err, &perr) && strings.Contains(perr.Message, "HTTP 5") {
		text += "; the provider failed upstream and may succeed if tried again, or it may not accept this combination of output types (check the preset's Text, Images and Audio boxes against the model)"
	}
	return fmt.Errorf("%w (%s)", err, text)
}

// mediaCompletion turns a media reply into the worker's output, summary and
// media list. Each file's description is the model's own text (or transcript);
// without one it falls back to the start of the brief so it always has a label.
func mediaCompletion(kinds []string, goal string, msg AssistantMessage) (string, string, []artifacts.Item) {
	text := strings.TrimSpace(msg.Content)
	what := strings.Join(kinds, " or ")
	if len(msg.Media) == 0 {
		out := "No " + what + " was returned. The model or provider answered with text only, so nothing was generated."
		if text != "" {
			out += "\n\nIts reply:\n" + text
		}
		return out, "No " + what + " was generated: the provider returned text only.", nil
	}
	items := make([]artifacts.Item, 0, len(msg.Media))
	counts := map[string]int{}
	for _, md := range msg.Media {
		alt := strings.TrimSpace(md.Description)
		if alt == "" {
			alt = text
		}
		if alt == "" {
			alt = "Generated " + md.Kind + " for: " + goal
		}
		items = append(items, artifacts.Item{Data: md.Data, Alt: alt})
		counts[md.Kind]++
	}
	var parts []string
	for _, k := range []string{ModalityImage, ModalityAudio} {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		}
	}
	summary := "Generated " + strings.Join(parts, " and ") + "."
	if text == "" {
		text = summary
	}
	return text, summary, items
}

// conversationModel implements orchestrator.ConversationModel over a Client.
type conversationModel struct {
	client *Client
	cfg    ModelConfig
}

// NewConversationModel returns an orchestrator.ConversationModel that sends
// conversation turns to the configured model.
func NewConversationModel(c *Client, cfg ModelConfig) (orchestrator.ConversationModel, error) {
	if err := checkModelArgs(c, cfg); err != nil {
		return nil, err
	}
	return &conversationModel{client: c, cfg: cfg}, nil
}

// Next encodes the request, calls the model and decodes the single resulting turn.
func (m *conversationModel) Next(ctx context.Context, request orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	if m.cfg.Context != nil {
		request.Context = m.cfg.Context(ctx)
	}
	if len(request.Images) > 0 && !(m.cfg.SeesImages && m.client.HasVision(ctx)) {
		request.Images = nil
	}
	encoded, err := chatcompletions.EncodeConversation(m.cfg.Model, request)
	if err != nil {
		return orchestrator.ConversationTurn{}, err
	}
	reply, resp, err := exchange(ctx, m.client, m.cfg, encoded)
	if err != nil {
		return orchestrator.ConversationTurn{}, err
	}
	turn, err := chatcompletions.DecodeConversationResponse(reply, request)
	if err != nil {
		return turn, err
	}
	if resp != nil {
		turn.Reasoning = orchestrator.CleanThought(resp.Message.Reasoning)
	}
	return turn, nil
}

// refusedStructure remembers instance+model pairs whose provider turned down
// structured output, so later calls skip it. It lives for the process only.
var refusedStructure sync.Map

// chatAdapted applies the structured-output policy around Client.Chat. The
// strict flag and response format are sent only when the plugin declares
// support, the model is known to accept them and the provider has not refused
// them before. If the provider rejects a request that used them, the call is
// repeated once without them and the refusal is remembered. Callers always
// keep the lenient reply parser, so a missing format costs nothing.
func (c *Client) chatAdapted(ctx context.Context, cfg ModelConfig, req Request) (*Response, error) {
	key := c.instanceID + "\x00" + cfg.Model
	if effort := ReasoningEffort(ctx); effort != "" && req.Reasoning == nil {
		if _, refused := refusedEffort.Load(key); !refused {
			if p, err := c.prepare(ctx); err == nil && hasDeclared(p.meta.Supports, "reasoning") {
				asked := req
				asked.Reasoning = &Reasoning{Effort: effort}
				resp, err := c.chatStructured(ctx, cfg, key, asked)
				var perr *Error
				if err != nil && errors.As(err, &perr) && perr.Code == "invalid_request" {
					refusedEffort.Store(key, true)
					return c.chatStructured(ctx, cfg, key, req)
				}
				return resp, err
			}
		}
	}
	return c.chatStructured(ctx, cfg, key, req)
}

// refusedEffort remembers instance+model pairs whose provider turned down a
// reasoning effort, so later calls skip it. It lives for the process only.
var refusedEffort sync.Map

// chatStructured is chatAdapted without the reasoning step.
func (c *Client) chatStructured(ctx context.Context, cfg ModelConfig, key string, req Request) (*Response, error) {
	if _, refused := refusedStructure.Load(key); refused {
		return c.Chat(ctx, stripStructure(req, true, true))
	}
	keepStrict, keepFormat := cfg.Features.StrictTools, cfg.Features.ResponseFormat
	if p, err := c.prepare(ctx); err == nil {
		keepStrict = keepStrict && hasDeclared(p.meta.Supports, "strict_tools")
		keepFormat = keepFormat && hasDeclared(p.meta.Supports, "response_format")
	} else {
		keepStrict, keepFormat = false, false
	}
	adapted := stripStructure(req, !keepStrict, !keepFormat)
	resp, err := c.Chat(ctx, adapted)
	var perr *Error
	if err != nil && errors.As(err, &perr) && perr.Code == "invalid_request" && usesStructure(adapted) {
		refusedStructure.Store(key, true)
		return c.Chat(ctx, stripStructure(adapted, true, true))
	}
	return resp, err
}

// usesStructure reports whether a request asks for strict tools or a response format.
func usesStructure(req Request) bool {
	if req.ResponseFormat != nil {
		return true
	}
	for _, t := range req.Tools {
		if t.Strict {
			return true
		}
	}
	return false
}

// stripStructure returns a copy of the request without the chosen structured-output asks.
func stripStructure(req Request, strict, format bool) Request {
	if format {
		req.ResponseFormat = nil
	}
	if strict && len(req.Tools) > 0 {
		tools := make([]Tool, len(req.Tools))
		copy(tools, req.Tools)
		for i := range tools {
			tools[i].Strict = false
		}
		req.Tools = tools
	}
	return req
}
