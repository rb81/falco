// These tests run the real bundled plugin on the media engine against fake
// provider servers: image and audio replies, the size limits, and the hostile
// replies (bad base64, wrong type, links, unrequested media).
package inference

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/appconfig"
	"falco/internal/artifacts"
	"falco/internal/pluginrt"
	"falco/internal/runner"
	"falco/internal/workers"
)

var (
	mediaOnce   sync.Once
	mediaEngine *pluginrt.WazeroEngine
	mediaErr    error
)

// sharedMediaEngine returns the larger-memory engine (creating it is slow).
func sharedMediaEngine(t *testing.T) *pluginrt.WazeroEngine {
	t.Helper()
	mediaOnce.Do(func() {
		mediaEngine, mediaErr = pluginrt.NewWazeroEngine(context.Background(), pluginrt.WazeroConfig{MemoryPages: MediaMemoryPages})
	})
	if mediaErr != nil {
		t.Fatal(mediaErr)
	}
	return mediaEngine
}

// pngBytes makes a PNG-looking blob of n bytes (signature plus filler).
func pngBytes(n int) []byte {
	b := bytes.Repeat([]byte{0x5a}, n)
	copy(b, "\x89PNG\r\n\x1a\n")
	return b
}

// mediaRequest asks for the given output kinds with no tools.
func mediaRequest(stream bool, kinds ...string) Request {
	r := userRequest(stream)
	r.OutputModalities = append([]string{ModalityText}, kinds...)
	return r
}

// mediaClient builds a client for the server with the media engine attached.
func mediaClient(t *testing.T, url string, withMedia bool) *Client {
	t.Helper()
	e := newEnv(t)
	c := e.compat(t, "pm", url+"/v1", true)
	if withMedia {
		c.media = sharedMediaEngine(t)
	}
	return c
}

// imageReply is a chat-completions reply carrying one image data URL.
func imageReply(data []byte) string {
	return `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"a cat",` +
		`"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(data) + `"}}]}}]}`
}

// TestMediaImageMaxSize runs an image of the largest allowed size through the
// real plugin; it pins the limits so a change that breaks them is noticed.
func TestMediaImageMaxSize(t *testing.T) {
	want := pngBytes(artifacts.MaxBytes)
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = io.WriteString(w, imageReply(want))
	}))
	defer srv.Close()
	resp, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(false, ModalityImage))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"modalities":["text","image"]`) {
		t.Fatalf("request did not ask for image output: %s", body)
	}
	if len(resp.Message.Media) != 1 || resp.Message.Media[0].MIME != "image/png" || !bytes.Equal(resp.Message.Media[0].Data, want) || resp.Message.Content != "a cat" {
		t.Fatalf("unexpected reply: %d media, text %q", len(resp.Message.Media), resp.Message.Content)
	}
}

// TestMediaOversizeRejected checks a too-large image is refused, not stored.
func TestMediaOversizeRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, imageReply(pngBytes(artifacts.MaxBytes+1024)))
	}))
	defer srv.Close()
	if _, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(false, ModalityImage)); err == nil {
		t.Fatal("oversize image accepted")
	}
}

// TestMediaNeedsMediaEngine checks media is never run on the normal engine.
func TestMediaNeedsMediaEngine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("provider called") }))
	defer srv.Close()
	_, err := mediaClient(t, srv.URL, false).Chat(context.Background(), mediaRequest(false, ModalityImage))
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
}

// TestNormalCallKeepsSmallLimit checks a plain call still cannot carry a big body.
func TestNormalCallKeepsSmallLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"`+strings.Repeat("a", 1500000)+`"}}]}`)
	}))
	defer srv.Close()
	if _, err := mediaClient(t, srv.URL, true).Chat(context.Background(), userRequest(false)); err == nil {
		t.Fatal("oversize plain reply accepted")
	}
}

// TestMediaHostileReplies covers replies the adapter must refuse.
func TestMediaHostileReplies(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(pngBytes(100))
	svg := base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`))
	wrap := func(url string) string {
		return `{"choices":[{"message":{"role":"assistant","content":"x","images":[{"type":"image_url","image_url":{"url":"` + url + `"}}]}}]}`
	}
	cases := map[string]string{
		"svg":           wrap("data:image/svg+xml;base64," + svg),
		"html":          wrap("data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("<html><script>x</script></html>"))),
		"bad base64":    wrap("data:image/png;base64,!!!notbase64"),
		"truncated":     wrap("data:image/png;base64," + good[:len(good)-3]),
		"remote link":   wrap("https://example.com/cat.png"),
		"audio as img":  wrap("data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("RIFF\x24\x00\x00\x00WAVEfmt "))),
		"five images":   `{"choices":[{"message":{"role":"assistant","content":"x","images":[` + strings.TrimSuffix(strings.Repeat(`{"image_url":{"url":"data:image/png;base64,`+good+`"}},`, 5), ",") + `]}}]}`,
		"empty content": `{"choices":[{"message":{"role":"assistant","content":null,"images":[{"image_url":{"url":""}}]}}]}`,
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, reply) }))
			defer srv.Close()
			resp, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(false, ModalityImage))
			if err == nil {
				t.Fatalf("accepted: %d media", len(resp.Message.Media))
			}
		})
	}
}

// TestMediaUnrequestedIgnored checks an image in a plain-text call is dropped, never kept.
func TestMediaUnrequestedIgnored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, imageReply(pngBytes(100)))
	}))
	defer srv.Close()
	resp, err := mediaClient(t, srv.URL, true).Chat(context.Background(), userRequest(false))
	if err == nil && len(resp.Message.Media) != 0 {
		t.Fatal("unrequested image kept")
	}
}

// TestMediaTextOnlyReply checks a provider that ignores the media request
// returns plain text with no media (the worker layer reports it).
func TestMediaTextOnlyReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"I cannot draw."}}]}`)
	}))
	defer srv.Close()
	resp, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(false, ModalityImage))
	if err != nil || len(resp.Message.Media) != 0 || resp.Message.Content != "I cannot draw." {
		t.Fatalf("%+v %v", resp, err)
	}
}

// TestMediaAudioStream checks a streamed pcm16 reply becomes a playable WAV with its transcript.
func TestMediaAudioStream(t *testing.T) {
	pcm := bytes.Repeat([]byte{1, 2}, 30000)
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		half := len(pcm) / 2
		for _, part := range [][]byte{pcm[:half], pcm[half:]} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"audio\":{\"data\":%q,\"transcript\":\"hel\"}}}]}\n\n", base64.StdEncoding.EncodeToString(part))
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	resp, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(false, ModalityAudio))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"modalities":["text","audio"]`) || !strings.Contains(body, `"pcm16"`) || !strings.Contains(body, `"stream":true`) {
		t.Fatalf("audio request wrong: %s", body)
	}
	if len(resp.Message.Media) != 1 || resp.Message.Media[0].MIME != "audio/wav" || len(resp.Message.Media[0].Data) != len(pcm)+44 {
		t.Fatalf("unexpected media: %+v", resp.Message.Media)
	}
	if !strings.Contains(resp.Message.Media[0].Description, "helhel") {
		t.Fatalf("transcript lost: %q", resp.Message.Media[0].Description)
	}
}

// TestMediaProviderError checks a provider failure is an error, not a success.
func TestMediaProviderError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"no image output"}}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	if _, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(false, ModalityImage)); err == nil {
		t.Fatal("provider error treated as success")
	}
}

// mediaWorker returns a worker model for a preset that makes the given output kinds.
func mediaWorker(t *testing.T, c *Client, kinds ...string) runner.Model {
	t.Helper()
	m, err := NewWorkerModel(c, ModelConfig{Model: "img", MaxOutputTokens: 100, OneShot: true, OutputModalities: append([]string{ModalityText}, kinds...)})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// mediaTurn runs one worker step and returns its completion.
func mediaTurn(t *testing.T, m runner.Model) *runner.Completion {
	t.Helper()
	turn, err := m.Next(context.Background(), runner.Request{Definition: workers.Definition{Goal: "draw a cat", Model: "p", MaxToolCalls: 1, MaxSeconds: 30}})
	if err != nil || turn.Complete == nil {
		t.Fatalf("turn: %+v %v", turn, err)
	}
	return turn.Complete
}

// TestWorkerModelMakesImage checks the worker path asks for media, sends no
// tools or JSON format, and returns the file for storage.
func TestWorkerModelMakesImage(t *testing.T) {
	var body string
	png := pngBytes(2000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = io.WriteString(w, imageReply(png))
	}))
	defer srv.Close()
	done := mediaTurn(t, mediaWorker(t, mediaClient(t, srv.URL, true), ModalityImage))
	if len(done.Media) != 1 || !bytes.Equal(done.Media[0].Data, png) || done.Output != "a cat" || !strings.Contains(done.Summary, "1 image") {
		t.Fatalf("completion: %+v", done)
	}
	if !strings.Contains(body, `"modalities":["text","image"]`) || strings.Contains(body, `"tools"`) || strings.Contains(body, "response_format") {
		t.Fatalf("request: %s", body)
	}
}

// TestWorkerModelTextOnlyIsHonest checks a provider that returns no image is reported as such.
func TestWorkerModelTextOnlyIsHonest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Sorry, no."}}]}`)
	}))
	defer srv.Close()
	done := mediaTurn(t, mediaWorker(t, mediaClient(t, srv.URL, true), ModalityImage))
	if len(done.Media) != 0 || !strings.Contains(done.Output, "No image was returned") || !strings.Contains(done.Summary, "text only") {
		t.Fatalf("completion: %+v", done)
	}
}

// textOnlyWorker returns a one-shot worker model that asks for text only.
func textOnlyWorker(t *testing.T, c *Client) runner.Model {
	t.Helper()
	m, err := NewWorkerModel(c, ModelConfig{Model: "img", MaxOutputTokens: 100, OneShot: true})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestTextOnlyPresetGetsMediaHint checks a model that answers with an image
// anyway (small or oversize) fails with a message that names the fix.
func TestTextOnlyPresetGetsMediaHint(t *testing.T) {
	for name, body := range map[string]string{
		"large": imageReply(pngBytes(3 << 20)),
		"empty": `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":""}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			m := textOnlyWorker(t, mediaClient(t, srv.URL, true))
			_, err := m.Next(context.Background(), runner.Request{Definition: workers.Definition{Goal: "draw", Model: "p", MaxToolCalls: 1, MaxSeconds: 30}})
			if err == nil {
				t.Fatal("text-only preset accepted an image reply")
			}
			t.Log(err)
			if !strings.Contains(err.Error(), "tick Images or Audio") {
				t.Fatalf("no hint: %v", err)
			}
			if strings.Contains(err.Error(), "press Update") {
				t.Fatalf("current plugin told to update: %v", err)
			}
		})
	}
}

// TestLacksMediaOutput checks the pinned-plugin check and the update message.
func TestLacksMediaOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	e := newEnv(t)
	old := e.bad(t)
	if !old.LacksMediaOutput(context.Background()) {
		t.Error("plugin without media capabilities not detected")
	}
	if e.compat(t, "cur", srv.URL, false).LacksMediaOutput(context.Background()) {
		t.Error("current plugin reported as old")
	}
	_, err := old.Chat(context.Background(), mediaRequest(false, ModalityImage))
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "press Update") {
		t.Fatalf("media request on an old plugin: %v", err)
	}
}

// TestModelOutputsFacts checks the plugin reports output modalities and an
// older list without the field still validates.
func TestModelOutputsFacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"img-model","context_length":1000,"architecture":{"output_modalities":["image","text","bogus"]}},{"id":"old","context_length":5}]}`)
	}))
	defer srv.Close()
	models, err := newEnv(t).compat(t, "pf", srv.URL+"/v1", false).ReferenceModels(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("%v %+v", err, models)
	}
	if got := strings.Join(models[0].Outputs, ","); got != "text,image" || len(models[1].Outputs) != 0 {
		t.Fatalf("outputs: %+v", models)
	}
}

// TestMediaSendsTextForTextAndImageModel runs a preset that ticked Images for a
// model whose facts also list text. The fake provider rejects image-only
// modalities with a 502, as the real one does for such models. It also checks
// text parts in the reply, and that without facts only the ticked box is sent.
func TestMediaSendsTextForTextAndImageModel(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Modalities []string `json:"modalities"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &b)
		sent = b.Modalities
		if len(b.Modalities) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":{"message":"Provider returned error"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":[{"type":"text","text":"Here is "},{"type":"text","text":"your cat"}],`+
			`"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,`+base64.StdEncoding.EncodeToString(pngBytes(2000))+`"}}]}}]}`)
	}))
	defer srv.Close()
	e := newEnv(t)
	e.compat(t, "pm", srv.URL+"/v1", true)
	ctx := context.Background()
	if err := e.config.PutWorkerModel(ctx, appconfig.WorkerModel{Name: "art", InstanceID: "pm", Model: "v/art", Capabilities: []string{"image"}, Mode: appconfig.ModeOneShot}); err != nil {
		t.Fatal(err)
	}
	r, err := NewResolver(e.config, e.store, sharedEngine(t), WithMediaEngine(sharedMediaEngine(t)))
	if err != nil {
		t.Fatal(err)
	}
	old := mediaRetryDelay
	mediaRetryDelay = time.Millisecond
	defer func() { mediaRetryDelay = old }()
	req := runner.Request{Definition: workers.Definition{Goal: "draw a cat", Model: "art", MaxToolCalls: 1, MaxSeconds: 30}}

	// Facts unknown: only the ticked output is sent, the 502 is retried once,
	// and the error carries the sent modalities and the upstream hint.
	_, err = r.WorkerModel().Next(ctx, req)
	if err == nil || !strings.Contains(err.Error(), "asked for output types: image") || !strings.Contains(err.Error(), "failed upstream") {
		t.Fatalf("error: %v", err)
	}

	// Facts known: text is added, in the documented order, and the reply works.
	if err := SaveProviderModels(ctx, e.config, "pm", []Model{{ID: "v/art", Outputs: []string{"text", "image"}}}); err != nil {
		t.Fatal(err)
	}
	turn, err := r.WorkerModel().Next(ctx, req)
	if err != nil || turn.Complete == nil || len(turn.Complete.Media) != 1 {
		t.Fatalf("turn: %+v %v", turn, err)
	}
	if strings.Join(sent, ",") != "image,text" || !strings.Contains(turn.Complete.Output, "Here is your cat") {
		t.Fatalf("sent %v output %q", sent, turn.Complete.Output)
	}
}

// TestProviderErrorDetailSurvives checks that a gateway's error detail
// (code, provider name, and metadata.raw as a string or an object) reaches the
// error, bounded and free of control characters, for a plain 502 and for an
// error frame inside a stream.
func TestProviderErrorDetailSurvives(t *testing.T) {
	long := strings.Repeat("x", 2000)
	cases := map[string]struct {
		stream bool
		body   string
		status int
		want   []string
	}{
		"raw string": {false, `{"error":{"message":"Provider returned error","code":502,"metadata":{"provider_name":"Acme","raw":"model rejects\u0000role developer"}}}`, 502,
			[]string{"HTTP 502: Provider returned error", "provider detail:", "code 502", "provider Acme", "model rejects role developer"}},
		"raw object": {false, `{"error":{"message":"Provider returned error","code":502,"metadata":{"raw":{"error":{"message":"bad modalities"}}}}}`, 502,
			[]string{"bad modalities"}},
		"long raw": {false, `{"error":{"message":"Provider returned error","code":502,"metadata":{"raw":"` + long + `"}}}`, 502, []string{"provider detail:"}},
		"stream frame": {true, "data: {\"error\":{\"message\":\"Provider returned error\",\"code\":502,\"metadata\":{\"raw\":\"upstream said no\"}}}\n\n", 200,
			[]string{"upstream said no"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			_, err := mediaClient(t, srv.URL, true).Chat(context.Background(), mediaRequest(c.stream, ModalityImage))
			if err == nil {
				t.Fatal("no error")
			}
			var perr *Error
			if !errors.As(err, &perr) || len(perr.Message) > MaxErrorMessageBytes {
				t.Fatalf("bad error: %v", err)
			}
			for _, want := range c.want {
				if !strings.Contains(perr.Message, want) {
					t.Errorf("missing %q in %q", want, perr.Message)
				}
			}
			if strings.ContainsAny(perr.Message, "\x00\n") {
				t.Errorf("control characters kept: %q", perr.Message)
			}
		})
	}
}

// TestMediaRequestShapeOnTheWire checks the bytes a media call sends through
// the real plugin: system roles, no name fields, labelled user text.
func TestMediaRequestShapeOnTheWire(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = io.WriteString(w, imageReply(pngBytes(500)))
	}))
	defer srv.Close()
	mediaTurn(t, mediaWorker(t, mediaClient(t, srv.URL, true), ModalityImage))
	if strings.Contains(body, `"developer"`) || strings.Contains(body, `"name"`) || !strings.Contains(body, `Goal:\ndraw a cat`) || !strings.Contains(body, `"system"`) {
		t.Fatalf("unexpected request shape: %s", body)
	}
}
