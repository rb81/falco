// This file runs the ElevenLabs voice plugin in the real plugin runtime against
// a fake transport: it checks the request the plugin builds (host, path, key
// reference, body), that audio pieces are passed on as they arrive (including
// objects split across chunks), and how failures are reported.
package bundled

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"falco/internal/httpegress"
	"falco/internal/pluginrt"
	"falco/internal/voice"
)

// elTransport records the request and replies with a canned body in chunks.
type elTransport struct {
	status int
	chunks []string
	req    httpegress.Request
}

// Do is not used by the plugin.
func (t *elTransport) Do(context.Context, httpegress.Request) (*httpegress.Response, error) {
	return nil, io.EOF
}

// DoStream records the request and returns the canned chunks one after another.
func (t *elTransport) DoStream(_ context.Context, r httpegress.Request) (*httpegress.StreamResponse, error) {
	t.req = r
	return &httpegress.StreamResponse{StatusCode: t.status, Headers: http.Header{},
		Body: io.NopCloser(strings.NewReader(strings.Join(t.chunks, "")))}, nil
}

var (
	elEngine     pluginrt.Engine
	elEngineErr  error
	elEngineOnce sync.Once
)

// runEL calls the plugin's speak operation and returns the emitted events and the output.
func runEL(t *testing.T, tr *elTransport, settings map[string]any, secrets []string) ([]map[string]any, map[string]any) {
	t.Helper()
	elEngineOnce.Do(func() {
		elEngine, elEngineErr = pluginrt.NewWazeroEngine(context.Background(), pluginrt.WazeroConfig{})
	})
	if elEngineErr != nil {
		t.Fatal(elEngineErr)
	}
	var events []map[string]any
	call := pluginrt.Call{
		PluginID: "tts-elevenlabs", InstanceID: "i", Code: TTSElevenLabs, Operation: "speak",
		Request: map[string]any{"text": "Hello there [laughs].", "voice": "rachel", "speed": 1.0, "settings": settings, "configured_secrets": secrets},
		Permissions: pluginrt.Permissions{Helpers: []string{"http", "log"},
			Destinations:   []pluginrt.ApprovedDestination{{Scheme: "https", Hostname: "api.elevenlabs.io", Port: 443}},
			SecretBindings: []pluginrt.SecretBinding{{Setting: "api_key", Scheme: "https", Hostname: "api.elevenlabs.io", Port: 443, Header: "xi-api-key"}}},
		Secrets: map[string]string{"api_key": "sk_test_key"},
		State:   pluginrt.NewMemoryStateStore(), HTTPClient: tr, Limits: voice.SpeakLimits(),
		OnEmit: func(raw json.RawMessage) error {
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			events = append(events, ev)
			return nil
		},
	}
	resp, err := elEngine.Call(context.Background(), call)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Output, &out); err != nil {
		t.Fatalf("output: %v", err)
	}
	return events, out
}

// TestElevenLabsSpeak checks the request and the streamed audio, with an
// object split across two chunks.
func TestElevenLabsSpeak(t *testing.T) {
	a := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1, 2}, 100))
	b := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3, 4}, 50))
	first := `{"audio_base64":"` + a + `","alignment":null}` + "\n" + `{"audio_base64":"`
	second := b + `"}` + "\n"
	tr := &elTransport{status: 200, chunks: []string{first, second}}
	events, out := runEL(t, tr, map[string]any{"consent": true, "model": "eleven_v3"}, []string{"api_key"})
	if len(events) != 2 || events[0]["type"] != "audio" || events[0]["pcm_b64"] != a || events[1]["pcm_b64"] != b {
		t.Fatalf("events: %v", events)
	}
	if out["rate"] != float64(24000) {
		t.Fatalf("output: %v", out)
	}
	if tr.req.Method != "POST" || !strings.HasPrefix(tr.req.URL, "https://api.elevenlabs.io/v1/text-to-speech/21m00Tcm4TlvDq8ikWAM/stream/with-timestamps?output_format=pcm_24000") {
		t.Fatalf("url: %s", tr.req.URL)
	}
	if tr.req.Headers.Get("xi-api-key") != "sk_test_key" {
		t.Fatalf("key header not injected by the core: %v", tr.req.Headers)
	}
	var body map[string]any
	_ = json.Unmarshal(tr.req.Body, &body)
	if body["text"] != "Hello there [laughs]." || body["model_id"] != "eleven_v3" || len(body) != 3 {
		t.Fatalf("body sends more or less than expected: %s", tr.req.Body)
	}
}

// TestElevenLabsFailures checks the guards and the error mapping.
func TestElevenLabsFailures(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		chunks   []string
		settings map[string]any
		secrets  []string
		code     string
	}{
		{"no key", 200, nil, map[string]any{"consent": true}, nil, "unauthorized"},
		{"no consent", 200, nil, map[string]any{}, []string{"api_key"}, "not_agreed"},
		{"bad key", 401, []string{`{"detail":{"message":"Invalid API key"}}`}, map[string]any{"consent": true}, []string{"api_key"}, "unauthorized"},
		{"quota", 429, []string{`{"detail":"quota exceeded"}`}, map[string]any{"consent": true}, []string{"api_key"}, "rate_limited"},
		{"unknown voice", 404, []string{`{}`}, map[string]any{"consent": true}, []string{"api_key"}, "not_found"},
		{"no audio", 200, []string{`{"alignment":null}`}, map[string]any{"consent": true}, []string{"api_key"}, "bad_response"},
		{"error in 200", 200, []string{`{"detail":"nope"}`}, map[string]any{"consent": true}, []string{"api_key"}, "upstream"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := &elTransport{status: c.status, chunks: c.chunks}
			_, out := runEL(t, tr, c.settings, c.secrets)
			e, _ := out["error"].(map[string]any)
			if e == nil || e["code"] != c.code {
				t.Fatalf("got %v, want code %s", out, c.code)
			}
			if strings.Contains(string(mustJSON(out)), "sk_test_key") {
				t.Fatal("error leaks the key")
			}
		})
	}
}

// mustJSON encodes a value for a substring check.
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
