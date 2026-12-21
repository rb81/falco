// This file checks requests before they leave the core and plugin output
// before the core uses it. Nothing here trusts the plugin.
package inference

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"falco/internal/artifacts"
	"falco/internal/pluginmeta"
	"falco/internal/toolcallid"
)

var (
	functionNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	messageNamePattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	errorCodePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// invalidRequest builds an ErrInvalidRequest with a plain-language reason.
func invalidRequest(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRequest, fmt.Sprintf(format, args...))
}

// unsupported builds an ErrUnsupported naming the missing declaration.
func unsupported(feature string) error {
	return fmt.Errorf("%w: plugin does not declare %s", ErrUnsupported, feature)
}

// outdatedForMedia is the error for a media request when the provider's pinned
// plugin version predates media output. The fix is the provider's Update button.
func outdatedForMedia(capability string) error {
	return fmt.Errorf("%w: the provider's plugin does not declare the %s capability, so it is out of date; open Settings, Models, Providers and press Update next to the provider (or use the notice at the top of Settings)", ErrUnsupported, capability)
}

// invalidResponse builds an ErrInvalidResponse with a plain-language reason.
func invalidResponse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidResponse, fmt.Sprintf(format, args...))
}

// cleanText reports whether s is valid UTF-8 within max bytes and has no NUL.
func cleanText(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// hasDeclared reports whether a front-matter list contains name.
func hasDeclared(list []string, name string) bool {
	for _, item := range list {
		if item == name {
			return true
		}
	}
	return false
}

// validateRequest checks every field's type and size and enforces the
// plugin's declared `capabilities` and `supports`. It never changes the
// request: an unsupported optional field is an error, not silently dropped.
func validateRequest(req *Request, meta *pluginmeta.Metadata) error {
	if req == nil {
		return invalidRequest("nil request")
	}
	if strings.TrimSpace(req.Model) == "" || !cleanText(req.Model, MaxModelBytes) || containsControl(req.Model) {
		return invalidRequest("model must be 1 to %d printable characters", MaxModelBytes)
	}
	if req.MaxOutputTokens < 1 || req.MaxOutputTokens > MaxOutputTokensCeiling {
		return invalidRequest("max_output_tokens must be from 1 to %d", MaxOutputTokensCeiling)
	}
	if err := validateMessages(req.Messages); err != nil {
		return err
	}
	if err := validateTools(req.Tools); err != nil {
		return err
	}
	if requestHasImages(req) && !hasDeclared(meta.Capabilities, "vision") {
		return unsupported("the vision capability")
	}
	if len(req.Tools) > 0 && !hasDeclared(meta.Capabilities, "tools") {
		return unsupported("the tools capability")
	}
	if req.Stream && !hasDeclared(meta.Capabilities, "streaming") {
		return unsupported("the streaming capability")
	}
	if err := validateModalities(req, meta); err != nil {
		return err
	}
	return validateOptional(req, meta)
}

// validateModalities checks the requested output modalities against the
// plugin's declared media capabilities. Media and tools do not mix: a media
// call is one request with one reply.
func validateModalities(req *Request, meta *pluginmeta.Metadata) error {
	if len(req.OutputModalities) == 0 {
		return nil
	}
	if len(req.OutputModalities) > 3 {
		return invalidRequest("too many output modalities")
	}
	seen := map[string]bool{}
	for _, m := range req.OutputModalities {
		if seen[m] {
			return invalidRequest("output modality %q is repeated", m)
		}
		seen[m] = true
		switch m {
		case ModalityText:
		case ModalityImage:
			if !hasDeclared(meta.Capabilities, "image_output") {
				return outdatedForMedia("image_output")
			}
		case ModalityAudio:
			if !hasDeclared(meta.Capabilities, "audio_output") {
				return outdatedForMedia("audio_output")
			}
		default:
			return invalidRequest("unknown output modality %q", m)
		}
	}
	if req.asksForMedia() && len(req.Tools) > 0 {
		return invalidRequest("a request for image or audio output cannot offer tools")
	}
	return nil
}

// containsControl reports whether s has control characters.
func containsControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// validateMessages checks roles, text, names and tool-call fields.
func validateMessages(messages []Message) error {
	if len(messages) == 0 || len(messages) > MaxMessages {
		return invalidRequest("messages must contain 1 to %d entries", MaxMessages)
	}
	var imageCount, imageChars int
	for i, m := range messages {
		if err := validateImages(m, i, &imageCount, &imageChars); err != nil {
			return err
		}
		switch m.Role {
		case RoleSystem, RoleDeveloper, RoleUser, RoleAssistant, RoleTool:
		default:
			return invalidRequest("message %d has an unknown role", i)
		}
		if !cleanText(m.Content, MaxContentBytes) {
			return invalidRequest("message %d content is not clean UTF-8 within %d bytes", i, MaxContentBytes)
		}
		if m.Name != "" && !messageNamePattern.MatchString(m.Name) {
			return invalidRequest("message %d name is not valid", i)
		}
		if m.Role == RoleTool {
			if !toolcallid.Valid(m.ToolCallID) {
				return invalidRequest("tool message %d needs a valid tool_call_id", i)
			}
		} else if m.ToolCallID != "" {
			return invalidRequest("message %d: tool_call_id is only for tool messages", i)
		}
		if len(m.ToolCalls) > 0 && m.Role != RoleAssistant {
			return invalidRequest("message %d: only assistant messages carry tool calls", i)
		}
		if len(m.ToolCalls) > MaxToolCalls {
			return invalidRequest("message %d has too many tool calls", i)
		}
		for _, call := range m.ToolCalls {
			if !toolcallid.Valid(call.ID) || !functionNamePattern.MatchString(call.Name) ||
				!jsonObjectString(call.Arguments, MaxToolArgumentBytes) {
				return invalidRequest("message %d has an invalid tool call", i)
			}
		}
	}
	return nil
}

// requestHasImages reports whether any message carries a picture.
func requestHasImages(req *Request) bool {
	for _, m := range req.Messages {
		if len(m.Images) > 0 {
			return true
		}
	}
	return false
}

// validateImages checks the pictures of one message and adds their size to
// the request total. Only user messages may carry pictures, and only common
// image types are allowed.
func validateImages(m Message, index int, count, chars *int) error {
	if len(m.Images) == 0 {
		return nil
	}
	if m.Role != RoleUser {
		return invalidRequest("message %d: only user messages carry images", index)
	}
	for _, img := range m.Images {
		switch img.MIME {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return invalidRequest("message %d has an image of an unsupported type", index)
		}
		if _, err := base64.StdEncoding.DecodeString(img.Data); err != nil || img.Data == "" {
			return invalidRequest("message %d has an image that is not valid base64", index)
		}
		*count++
		*chars += len(img.Data)
	}
	if *count > MaxImagesPerRequest || *chars > MaxImageChars {
		return invalidRequest("too many or too large images (up to %d, %d bytes of text)", MaxImagesPerRequest, MaxImageChars)
	}
	return nil
}

// validateTools checks tool names, descriptions and schemas.
func validateTools(tools []Tool) error {
	if len(tools) > MaxTools {
		return invalidRequest("too many tools")
	}
	seen := make(map[string]bool, len(tools))
	for _, t := range tools {
		if !functionNamePattern.MatchString(t.Name) || seen[t.Name] {
			return invalidRequest("tool names must be unique and match [A-Za-z0-9_-]{1,64}")
		}
		seen[t.Name] = true
		if !cleanText(t.Description, MaxDescriptionBytes) || len(t.InputSchema) > MaxSchemaBytes ||
			!isJSONObject(t.InputSchema) {
			return invalidRequest("tool %q has an invalid description or input_schema", t.Name)
		}
	}
	return nil
}

// validateOptional checks optional fields and requires a `supports` entry for each one used.
func validateOptional(req *Request, meta *pluginmeta.Metadata) error {
	if req.Temperature != nil {
		if !hasDeclared(meta.Supports, "temperature") {
			return unsupported("temperature in supports")
		}
		if math.IsNaN(*req.Temperature) || *req.Temperature < 0 || *req.Temperature > 2 {
			return invalidRequest("temperature must be from 0 to 2")
		}
	}
	if req.TopP != nil {
		if !hasDeclared(meta.Supports, "top_p") {
			return unsupported("top_p in supports")
		}
		if math.IsNaN(*req.TopP) || *req.TopP < 0 || *req.TopP > 1 {
			return invalidRequest("top_p must be from 0 to 1")
		}
	}
	if req.Stop != nil {
		if !hasDeclared(meta.Supports, "stop") {
			return unsupported("stop in supports")
		}
		if len(req.Stop) == 0 || len(req.Stop) > MaxStopSequences {
			return invalidRequest("stop must hold 1 to %d sequences", MaxStopSequences)
		}
		for _, s := range req.Stop {
			if s == "" || !cleanText(s, MaxStopBytes) {
				return invalidRequest("stop sequences must be non-empty clean text")
			}
		}
	}
	if req.Reasoning != nil {
		if !hasDeclared(meta.Supports, "reasoning") {
			return unsupported("reasoning in supports")
		}
		switch req.Reasoning.Effort {
		case "low", "medium", "high":
		default:
			return invalidRequest("reasoning effort must be low, medium or high")
		}
	}
	if req.ResponseFormat != nil {
		if !hasDeclared(meta.Supports, "response_format") {
			return unsupported("response_format in supports")
		}
		rf := req.ResponseFormat
		if !functionNamePattern.MatchString(rf.Name) || len(rf.Schema) > MaxSchemaBytes || !isJSONObject(rf.Schema) {
			return invalidRequest("response_format needs a name and a JSON-object schema")
		}
	}
	for _, t := range req.Tools {
		if t.Strict && !hasDeclared(meta.Supports, "strict_tools") {
			return unsupported("strict_tools in supports")
		}
	}
	if len(req.Options) > 0 {
		if !hasDeclared(meta.Supports, "options") {
			return unsupported("options in supports")
		}
		return validateOptions(req.Options, meta)
	}
	return nil
}

// ValidateOptions checks a saved options object against the plugin's declared
// option schema. The settings pages call it before saving a model or preset,
// so a typo is refused at save time instead of failing every worker call.
func ValidateOptions(raw json.RawMessage, meta *pluginmeta.Metadata) error {
	if len(raw) == 0 {
		return nil
	}
	if !hasDeclared(meta.Supports, "options") {
		return unsupported("options in supports")
	}
	return validateOptions(raw, meta)
}

// validateOptions checks the options object against the schema the plugin declared.
func validateOptions(raw json.RawMessage, meta *pluginmeta.Metadata) error {
	if len(raw) > MaxOptionsBytes || !isJSONObject(raw) {
		return invalidRequest("options must be a JSON object within %d bytes", MaxOptionsBytes)
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		return invalidRequest("options are not valid JSON")
	}
	schema := pluginmeta.Metadata{Settings: meta.Options}
	if err := schema.ValidateSettings(values); err != nil {
		return invalidRequest("options: %v", err)
	}
	return nil
}

// isJSONObject reports whether data is exactly one JSON object.
func isJSONObject(data []byte) bool {
	var object map[string]json.RawMessage
	return json.Valid(data) && json.Unmarshal(data, &object) == nil && object != nil
}

// jsonObjectString reports whether s is a JSON object within max bytes.
func jsonObjectString(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && isJSONObject([]byte(s))
}

// wireResponse is the exact shape a plugin may return from chat.
type wireResponse struct {
	Message *struct {
		Content   *string     `json:"content"`
		ToolCalls []ToolCall  `json:"tool_calls"`
		Reasoning string      `json:"reasoning"`
		Media     []wireMedia `json:"media"`
	} `json:"message"`
	FinishReason string `json:"finish_reason"`
	Usage        *Usage `json:"usage"`
	Error        *Error `json:"error"`
}

// wireMedia is one media item as a plugin reports it: base64 text, the kind,
// and for bare PCM audio the format and sample rate. The plugin's idea of the
// file type is not used; parseMedia sniffs the bytes.
type wireMedia struct {
	Kind string `json:"kind"`
	Data string `json:"data"`
	// Chunks is the other way to send audio: base64 pieces, each decoded on
	// its own and joined (a stream pads every piece separately).
	Chunks      []string `json:"chunks"`
	Format      string   `json:"format"`
	SampleRate  int      `json:"sample_rate"`
	Description string   `json:"description"`
}

// maxBase64Chars is the longest base64 text that can hold MaxBytes of data.
var maxBase64Chars = (artifacts.MaxBytes+2)/3*4 + 4

// parseMedia decodes and checks the media a plugin returned. It rejects, with
// a plain reason and without storing anything: media nobody asked for, too
// many items, text that is not strict base64 (this also catches truncation),
// oversize data, bytes that are not an allowed image or audio type, and a
// kind that differs from what the bytes are. A "pcm16" item is wrapped in a
// WAV header here, so everything that leaves this function is a playable file.
func parseMedia(items []wireMedia, req *Request) ([]Media, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if !req.asksForMedia() {
		return nil, invalidResponse("media returned but not requested")
	}
	if len(items) > artifacts.MaxPerResult {
		return nil, invalidResponse("more than %d media items", artifacts.MaxPerResult)
	}
	wanted := map[string]bool{}
	for _, m := range req.OutputModalities {
		wanted[m] = true
	}
	out := make([]Media, 0, len(items))
	for i, w := range items {
		if w.Kind != ModalityImage && w.Kind != ModalityAudio || !wanted[w.Kind] {
			return nil, invalidResponse("media item %d has a kind that was not requested", i+1)
		}
		pieces := w.Chunks
		if w.Data != "" {
			if len(pieces) > 0 {
				return nil, invalidResponse("media item %d has both data and chunks", i+1)
			}
			pieces = []string{w.Data}
		}
		var data []byte
		total := 0
		for _, piece := range pieces {
			if total += len(piece); total > maxBase64Chars {
				return nil, invalidResponse("media item %d is larger than %d bytes", i+1, artifacts.MaxBytes)
			}
			part, err := base64.StdEncoding.Strict().DecodeString(piece)
			if err != nil {
				return nil, invalidResponse("media item %d is not valid base64 (it may be cut short)", i+1)
			}
			data = append(data, part...)
		}
		if len(data) == 0 {
			return nil, invalidResponse("media item %d is empty", i+1)
		}
		var err error
		if w.Format == "pcm16" {
			if w.Kind != ModalityAudio {
				return nil, invalidResponse("media item %d: pcm16 is audio", i+1)
			}
			if data, err = artifacts.WAVFromPCM16(data, w.SampleRate); err != nil {
				return nil, invalidResponse("media item %d is not valid PCM audio", i+1)
			}
		} else if w.Format != "" {
			return nil, invalidResponse("media item %d has an unknown format", i+1)
		}
		if len(data) > artifacts.MaxBytes {
			return nil, invalidResponse("media item %d is larger than %d bytes", i+1, artifacts.MaxBytes)
		}
		mime, kind, err := artifacts.Sniff(data)
		if err != nil || string(kind) != w.Kind {
			return nil, invalidResponse("media item %d is not an allowed %s file", i+1, w.Kind)
		}
		if !cleanText(w.Description, MaxContentBytes) {
			return nil, invalidResponse("media item %d description is not clean text", i+1)
		}
		out = append(out, Media{Kind: w.Kind, MIME: mime, Data: data, Description: w.Description})
	}
	return out, nil
}

// decodeStrict decodes one JSON value, rejecting unknown fields and trailing data.
func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("trailing data")
	}
	return nil
}

// validateError checks a plugin error object. A plugin may only describe a
// failure; it cannot make the core do anything else.
func validateError(e *Error) error {
	if !errorCodePattern.MatchString(e.Code) || !cleanText(e.Message, MaxErrorMessageBytes) || strings.TrimSpace(e.Message) == "" {
		return invalidResponse("malformed error object")
	}
	return nil
}

// parseChat checks one chat output against the request that produced it.
// newID makes an ID for a tool call the provider left unnamed.
func parseChat(output []byte, req *Request, newID func() string) (*Response, error) {
	var wire wireResponse
	if err := decodeStrict(output, &wire); err != nil {
		return nil, invalidResponse("not a valid chat response: %v", err)
	}
	if wire.Error != nil {
		if wire.Message != nil || wire.FinishReason != "" || wire.Usage != nil {
			return nil, invalidResponse("error mixed with a result")
		}
		if err := validateError(wire.Error); err != nil {
			return nil, err
		}
		return nil, wire.Error
	}
	if wire.Message == nil || wire.Message.Content == nil || wire.Usage == nil {
		return nil, invalidResponse("message, finish_reason and usage are required")
	}
	switch wire.FinishReason {
	case FinishStop, FinishLength, FinishToolCalls, FinishContentFilter, FinishOther:
	default:
		return nil, invalidResponse("unknown finish_reason")
	}
	if wire.Usage.InputTokens < 0 || wire.Usage.OutputTokens < 0 ||
		wire.Usage.InputTokens > MaxTokenCount || wire.Usage.OutputTokens > MaxTokenCount {
		return nil, invalidResponse("usage out of range")
	}
	msg := wire.Message
	if !cleanText(*msg.Content, MaxContentBytes) || !cleanText(msg.Reasoning, MaxContentBytes) {
		return nil, invalidResponse("text is not clean UTF-8 within %d bytes", MaxContentBytes)
	}
	if len(msg.ToolCalls) > MaxToolCalls {
		return nil, invalidResponse("too many tool calls")
	}
	allowed := make(map[string]bool, len(req.Tools))
	for _, t := range req.Tools {
		allowed[t.Name] = true
	}
	seen := make(map[string]bool, len(msg.ToolCalls))
	calls := make([]ToolCall, 0, len(msg.ToolCalls))
	for _, c := range msg.ToolCalls {
		if !allowed[c.Name] {
			return nil, invalidResponse("tool call names a tool that was not offered")
		}
		if !jsonObjectString(c.Arguments, MaxToolArgumentBytes) {
			return nil, invalidResponse("tool call arguments must be a JSON object within %d bytes", MaxToolArgumentBytes)
		}
		if c.ID == "" {
			c.ID = newID()
		}
		if !toolcallid.Valid(c.ID) || seen[c.ID] {
			return nil, invalidResponse("tool call ID is invalid or repeated")
		}
		seen[c.ID] = true
		calls = append(calls, c)
	}
	finish := wire.FinishReason
	switch {
	case finish == FinishToolCalls && len(calls) == 0:
		return nil, invalidResponse("finish_reason tool_calls without tool calls")
	case len(calls) > 0 && finish == FinishStop:
		// Some servers say "stop" even when they return calls; the calls decide.
		finish = FinishToolCalls
	case len(calls) > 0 && finish != FinishToolCalls:
		return nil, invalidResponse("tool calls with finish_reason %s", finish)
	}
	media, err := parseMedia(msg.Media, req)
	if err != nil {
		return nil, err
	}
	return &Response{
		Message:      AssistantMessage{Content: *msg.Content, ToolCalls: calls, Reasoning: msg.Reasoning, Media: media},
		FinishReason: finish,
		Usage:        *wire.Usage,
	}, nil
}

// parseModels checks a list_models output.
func parseModels(output []byte) ([]Model, error) {
	var wire struct {
		Models []Model `json:"models"`
		Error  *Error  `json:"error"`
	}
	if err := decodeStrict(output, &wire); err != nil {
		return nil, invalidResponse("not a valid model list: %v", err)
	}
	if wire.Error != nil {
		if wire.Models != nil {
			return nil, invalidResponse("error mixed with a result")
		}
		if err := validateError(wire.Error); err != nil {
			return nil, err
		}
		return nil, wire.Error
	}
	if wire.Models == nil || len(wire.Models) > MaxModels {
		return nil, invalidResponse("models must hold at most %d entries", MaxModels)
	}
	seen := make(map[string]bool, len(wire.Models))
	for _, m := range wire.Models {
		if m.ID == "" || !cleanText(m.ID, MaxModelBytes) || !cleanText(m.Name, MaxModelBytes) ||
			m.ContextLength < 0 || m.ContextLength > MaxTokenCount || seen[m.ID] || !validFacts(m) {
			return nil, invalidResponse("malformed or repeated model entry")
		}
		seen[m.ID] = true
	}
	return wire.Models, nil
}

// parseEvent checks one stream event from ctx.emit.
func parseEvent(raw []byte) (Event, error) {
	var ev Event
	if err := decodeStrict(raw, &ev); err != nil {
		return Event{}, invalidResponse("malformed stream event")
	}
	if ev.Type != EventText && ev.Type != EventReasoning {
		return Event{}, invalidResponse("unknown stream event type")
	}
	if ev.Delta == "" || !cleanText(ev.Delta, MaxEventDeltaBytes) {
		return Event{}, invalidResponse("stream delta must be non-empty clean text within %d bytes", MaxEventDeltaBytes)
	}
	return ev, nil
}

// keptParams and keptInputs are the only features accepted in a model list, so
// a large or odd answer cannot bloat what is stored.
var (
	keptParams = []string{"tools", "tool_choice", "response_format", "structured_outputs", "strict_tool_schemas", "reasoning"}
	keptInputs = []string{"text", "image", "file", "audio", "video"}
	// keptOutputs are the output kinds Falco can store (see artifacts).
	keptOutputs = []string{"text", "image", "audio"}
)

// validFacts checks the optional facts of a listed model: prices must be
// finite and not negative, and features must come from the known sets.
func validFacts(m Model) bool {
	bad := func(p float64) bool { return p < 0 || p != p || p > 1 }
	if bad(m.PromptPrice) || bad(m.CompletionPrice) || len(m.Params) > len(keptParams) || len(m.Inputs) > len(keptInputs) || len(m.Outputs) > len(keptOutputs) {
		return false
	}
	for _, p := range m.Params {
		if !slices.Contains(keptParams, p) {
			return false
		}
	}
	for _, in := range m.Inputs {
		if !slices.Contains(keptInputs, in) {
			return false
		}
	}
	for _, out := range m.Outputs {
		if !slices.Contains(keptOutputs, out) {
			return false
		}
	}
	return true
}
