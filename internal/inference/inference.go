// Package inference is Falco's inference adapter. It sends chat requests to an
// inference plugin instance, validates every request going out and every
// response coming back, and exposes the result to the worker runner and the
// orchestrator. It knows nothing about vendors: all provider details live in
// the plugin. See docs/inference.md for the contract.
package inference

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Adapter-enforced bounds. They are deliberately smaller than the plugin
// runtime's hard limits so that a request and its settings always fit.
const (
	// MaxRequestBytes bounds the JSON request handed to the plugin (the runtime allows 1 MiB including settings).
	MaxRequestBytes = 960 << 10
	// MaxMessages bounds the messages in one request.
	MaxMessages = 4096
	// MaxContentBytes bounds one message and one response text.
	MaxContentBytes = 1 << 20
	// MaxImagesPerRequest and MaxImageChars bound the pictures in one request.
	// The provider call itself is limited to 1 MB, so the base64 text of all
	// pictures together stays well below it.
	MaxImagesPerRequest = 4
	MaxImageChars       = 560000
	// MaxToolCalls bounds the tool calls in one message.
	MaxToolCalls = 16
	// MaxTools bounds the tool definitions in one request.
	MaxTools = 128
	// MaxToolArgumentBytes bounds one tool call's JSON arguments.
	MaxToolArgumentBytes = 32 << 10
	// MaxSchemaBytes bounds one tool input schema.
	MaxSchemaBytes = 64 << 10
	// MaxDescriptionBytes bounds one tool description.
	MaxDescriptionBytes = 4 << 10
	// MaxOutputTokensCeiling is the largest max_output_tokens accepted.
	MaxOutputTokensCeiling = 1_000_000
	// MaxOptionsBytes bounds the provider options object.
	MaxOptionsBytes = 16 << 10
	// MaxModelBytes bounds a model identifier.
	MaxModelBytes = 256
	// MaxStopSequences bounds the stop list length.
	MaxStopSequences = 4
	// MaxStopBytes bounds one stop sequence.
	MaxStopBytes = 256
	// MaxEventDeltaBytes bounds one stream event's text.
	MaxEventDeltaBytes = 32 << 10
	// MaxErrorMessageBytes bounds a plugin error message.
	MaxErrorMessageBytes = 600
	// MaxModels bounds a list_models answer.
	MaxModels = 5000
	// MaxTokenCount bounds reported token usage.
	MaxTokenCount = 1 << 40

	// DefaultTimeout is the wall-clock limit for one plugin call (the runtime's maximum).
	DefaultTimeout = 5 * time.Minute
)

// Message roles accepted in a request.
const (
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Finish reasons a plugin may return.
const (
	FinishStop          = "stop"
	FinishLength        = "length"
	FinishToolCalls     = "tool_calls"
	FinishContentFilter = "content_filter"
	FinishOther         = "other"
)

// Request is the neutral chat request. Optional fields (Temperature, TopP,
// Stop, Reasoning, Options) are sent only when the plugin declares them in
// its `supports` list; the adapter rejects them otherwise.
type Request struct {
	Model           string     `json:"model"`
	Messages        []Message  `json:"messages"`
	Tools           []Tool     `json:"tools,omitempty"`
	MaxOutputTokens int        `json:"max_output_tokens"`
	Stream          bool       `json:"stream"`
	Temperature     *float64   `json:"temperature,omitempty"`
	TopP            *float64   `json:"top_p,omitempty"`
	Stop            []string   `json:"stop,omitempty"`
	Reasoning       *Reasoning `json:"reasoning,omitempty"`
	// Options holds provider-specific settings as a flat JSON object. It is
	// checked against the options schema in the plugin's front matter.
	Options json.RawMessage `json:"options,omitempty"`
	// ResponseFormat asks the model to reply with JSON that matches a schema.
	// Like Tool.Strict it is a best-effort request: the adapter withholds it
	// when the plugin or the model is not known to support it, and callers must
	// still cope with an unstructured reply. Plugins declare it in `supports`.
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
	// OutputModalities asks for more than text: "text", "image" and "audio".
	// It is empty for an ordinary text request. A plugin declares the media
	// it can produce with the image_output and audio_output capabilities,
	// and a request that asks for media cannot offer tools. Such a call
	// runs with the larger limits described in docs/artifacts.md.
	OutputModalities []string `json:"output_modalities,omitempty"`
}

// Output modality names.
const (
	ModalityText  = "text"
	ModalityImage = "image"
	ModalityAudio = "audio"
)

// asksForMedia reports whether the request wants image or audio output.
func (r *Request) asksForMedia() bool {
	for _, m := range r.OutputModalities {
		if m == ModalityImage || m == ModalityAudio {
			return true
		}
	}
	return false
}

// ResponseFormat names a JSON schema the reply should follow. Strict asks the
// provider to enforce it exactly.
type ResponseFormat struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict,omitempty"`
}

// Features are the structured-output abilities known for one model. The
// resolver fills them from the reference model list; an unknown model has none, so
// nothing optional is sent to it.
type Features struct {
	StrictTools    bool
	ResponseFormat bool
}

// Message is one conversation message. Name labels the source of a user or
// developer message and is optional.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Images are pictures the user sent with this message (user messages
	// only). A plugin gets them only if it declares the vision capability.
	Images     []Image    `json:"images,omitempty"`
	Name       string     `json:"name,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// Image is one picture in a message: its media type and base64 data.
type Image struct {
	MIME string `json:"mime"`
	Data string `json:"data"`
}

// ToolCall is one function call requested by the model. Arguments is a JSON
// object encoded as a string.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool describes one function the model may call.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	// Strict asks the provider to enforce InputSchema exactly. It is
	// best-effort in the same way as Request.ResponseFormat.
	Strict bool `json:"strict,omitempty"`
}

// Reasoning asks the model to think harder or less (low, medium or high).
type Reasoning struct {
	Effort string `json:"effort"`
}

// Response is the validated neutral chat response.
type Response struct {
	Message      AssistantMessage `json:"message"`
	FinishReason string           `json:"finish_reason"`
	Usage        Usage            `json:"usage"`
}

// AssistantMessage is the model's reply. Reasoning is optional thinking text.
type AssistantMessage struct {
	Content   string     `json:"content"`
	ToolCalls []ToolCall `json:"tool_calls"`
	Reasoning string     `json:"reasoning,omitempty"`
	// Media holds the images and audio the model produced. The adapter has
	// decoded and checked them (see parseMedia); Data is the finished file.
	Media []Media `json:"-"`
}

// Media is one checked image or audio clip. MIME comes from the bytes, never
// from the provider. Description is the provider's transcript or caption.
type Media struct {
	Kind        string
	MIME        string
	Data        []byte
	Description string
}

// Usage reports token counts. Zero means the provider did not report a value.
type Usage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

// EventType names a stream event kind.
type EventType string

// Stream event kinds.
const (
	EventText      EventType = "text"
	EventReasoning EventType = "reasoning"
)

// Event is one streamed fragment of the reply.
type Event struct {
	Type  EventType `json:"type"`
	Delta string    `json:"delta"`
}

// Model describes one model reported by list_models.
type Model struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	ContextLength int64  `json:"context_length,omitempty"`
	// PromptPrice and CompletionPrice are US dollars per token, when the
	// the reference list gives them. Zero means unknown or free.
	PromptPrice     float64 `json:"prompt_price,omitempty"`
	CompletionPrice float64 `json:"completion_price,omitempty"`
	// Params are the request features the reference list says the model accepts
	// (only the ones Falco cares about, see keptParams), and Inputs are the
	// kinds of input it reads (text, image, ...). Both are empty when the list
	// gave no information, which is not the same as "unsupported".
	Params []string `json:"params,omitempty"`
	Inputs []string `json:"inputs,omitempty"`
	// Outputs are the kinds of output it makes (text, image, audio). Empty means
	// the list did not say; older saved lists have no such field.
	Outputs []string `json:"outputs,omitempty"`
}

// Known reports whether the list said anything about this model's features.
func (m Model) Known() bool { return len(m.Params) > 0 }

// Has reports whether the model lists the given request parameter.
func (m Model) Has(param string) bool {
	for _, p := range m.Params {
		if p == param {
			return true
		}
	}
	return false
}

// Error is a failure reported by the plugin (the provider said no, the network
// failed, and so on). Retryable tells callers whether trying again may help.
type Error struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	return fmt.Sprintf("inference: provider error %s: %s", e.Code, e.Message)
}

// Sentinel errors. Use errors.Is to test for them.
var (
	// ErrInvalidRequest means the request broke the adapter contract and was not sent.
	ErrInvalidRequest = errors.New("inference: invalid request")
	// ErrUnsupported means the request uses a feature the plugin did not declare.
	ErrUnsupported = errors.New("inference: unsupported by plugin")
	// ErrInvalidResponse means the plugin returned data that broke the contract.
	ErrInvalidResponse = errors.New("inference: invalid plugin response")
	// ErrNotInference means the instance does not belong to an inference plugin.
	ErrNotInference = errors.New("inference: instance is not an inference plugin")
)
