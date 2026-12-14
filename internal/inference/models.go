// This file adapts the Client to the two model interfaces the core uses
// (worker runner and orchestrator conversation). It reuses the existing
// Chat Completions codec so protocol rules stay in one place: the codec's
// request JSON is converted to the neutral request, and the neutral response
// is converted back to a Chat Completions reply for the codec to decode.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/chatcompletions"
	"falco/internal/orchestrator"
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
	// OnUsage, if set, is called after each successful call with the call's
	// context (which can identify the conversation).
	OnUsage func(context.Context, UsageRecord)
}

// wireRequest mirrors the codec's request JSON, rejecting fields it does not know.
type wireRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role      string  `json:"role"`
		Content   *string `json:"content"`
		Name      string  `json:"name"`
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
		} `json:"function"`
	} `json:"tools"`
	ToolChoice        string `json:"tool_choice"`
	ParallelToolCalls *bool  `json:"parallel_tool_calls"`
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
	req := Request{Model: cfg.Model, MaxOutputTokens: max, Stream: cfg.Stream, Options: cfg.Options, Reasoning: cfg.Reasoning}
	for _, m := range w.Messages {
		msg := Message{Role: m.Role, Name: m.Name, ToolCallID: m.ToolCallID}
		if m.Content != nil {
			msg.Content = *m.Content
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
		req.Tools = append(req.Tools, Tool{Name: t.Function.Name, Description: t.Function.Description, InputSchema: schema})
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
	resp, err := c.Chat(ctx, req)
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
		return runner.Turn{}, err
	}
	turn, err := decode(reply)
	if err != nil {
		return runner.Turn{}, err
	}
	turn.Reasoning = resp.Message.Reasoning
	return turn, nil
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
	encoded, err := chatcompletions.EncodeConversation(m.cfg.Model, request)
	if err != nil {
		return orchestrator.ConversationTurn{}, err
	}
	reply, _, err := exchange(ctx, m.client, m.cfg, encoded)
	if err != nil {
		return orchestrator.ConversationTurn{}, err
	}
	return chatcompletions.DecodeConversationResponse(reply, request)
}
