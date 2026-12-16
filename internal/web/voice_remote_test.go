// This file tests the remote voice endpoints: speaking streams audio and
// sends only the redacted text, refuses a voice that is not set up or not
// remote, maps errors, and saving never echoes the key.
package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/storage"
	"falco/internal/voice"
)

// rStore holds one remote tts plugin "r".
type rStore struct{ inst plugins.Instance }

func rPlugin() plugins.Plugin {
	return plugins.Plugin{ID: "r", Adapter: voice.Adapter, Meta: pluginmeta.Metadata{
		Settings: []pluginmeta.Setting{{Name: "api_key", Type: "secret"}, {Name: "consent", Type: "boolean"}},
		Voice:    &pluginmeta.Voice{Kind: "tts", Runtime: "remote", AccountVoices: true, SampleRate: 24000, Voices: []pluginmeta.VoiceChoice{{ID: "v", Label: "V"}}}}}
}
func (s rStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "r" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return rPlugin(), nil
}
func (s rStore) ListPlugins(context.Context, string) ([]plugins.Plugin, error) {
	return []plugins.Plugin{rPlugin()}, nil
}
func (s rStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) {
	return []plugins.Instance{s.inst}, nil
}
func (s rStore) RuntimeConfig(context.Context, string) (pluginrt.Call, map[string]any, error) {
	return pluginrt.Call{}, s.inst.Settings, nil
}
func (s rStore) UpdateSettings(context.Context, string, map[string]any, []string, *bool, *bool) (plugins.Instance, error) {
	return s.inst, nil
}

// rEngine records the text it was given and emits one audio event or an error.
type rEngine struct {
	seen *string
	out  string
}

func (e rEngine) Call(_ context.Context, c pluginrt.Call) (pluginrt.Response, error) {
	if t, ok := c.Request.(map[string]any)["text"].(string); ok {
		*e.seen = t
	}
	if e.out == "" {
		_ = c.OnEmit(json.RawMessage(`{"type":"audio","pcm_b64":"` + base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}) + `"}`))
		return pluginrt.Response{Output: json.RawMessage(`{"rate":24000}`)}, nil
	}
	return pluginrt.Response{Output: json.RawMessage(e.out)}, nil
}
func (rEngine) Close(context.Context) error { return nil }

// remoteServer builds a server with the remote plugin chosen as the voice.
func remoteServer(t *testing.T, ready bool, out string, seen *string) *http.ServeMux {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	inst := plugins.Instance{ID: "i", Enabled: true, Settings: map[string]any{"consent": ready}}
	if ready {
		inst.ConfiguredSecrets = []string{"api_key"}
	}
	prefs := voice.NewPrefsStore(db)
	if err := prefs.Save(context.Background(), voice.Prefs{TTSPlugin: "r", TTSVoice: "v", Speed: 1}); err != nil {
		t.Fatal(err)
	}
	svc := &voice.Service{Client: voice.NewClient(rEngine{seen, out}, rStore{inst}), Prefs: prefs, Modes: voice.NewModes()}
	red, _ := redact.New(nil)
	s := &Server{d: Deps{Voice: svc, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.voiceRoutes(mux)
	return mux
}

// TestSpeakVoice checks the streamed audio and the refusals.
func TestSpeakVoice(t *testing.T) {
	var seen string
	mux := remoteServer(t, true, "", &seen)
	w := do(mux, "POST", "/api/voice/speak", `{"text":"Hello there."}`)
	if w.Code != 200 || w.Header().Get("X-Sample-Rate") != "24000" || w.Body.Len() != 4 || seen != "Hello there." {
		t.Fatalf("speak: %d %v %d %q", w.Code, w.Header(), w.Body.Len(), seen)
	}
	for name, body := range map[string]string{"empty": `{"text":" "}`, "long": `{"text":"` + strings.Repeat("a", maxSpeakText+1) + `"}`} {
		if c := do(mux, "POST", "/api/voice/speak", body).Code; c != 400 {
			t.Errorf("%s: %d", name, c)
		}
	}
	if c := do(mux, "POST", "/api/voice/speak", `{"text":"Hi.","plugin":"r","voice":"nope"}`).Code; c != 400 {
		t.Fatalf("unknown voice: %d", c)
	}
	if c := do(mux, "POST", "/api/voice/speak", `{"text":"Hi.","voice":"v","speed":9}`).Code; c != 400 {
		t.Fatalf("speed: %d", c)
	}
	if c := do(mux, "POST", "/api/voice/speak", `{"text":"Hi.","plugin":"r","voice":"v","speed":1.2}`).Code; c != 200 {
		t.Fatalf("try before saving: %d", c)
	}
	seen = ""
	if c := do(remoteServer(t, false, "", &seen), "POST", "/api/voice/speak", `{"text":"Hi."}`).Code; c != 409 {
		t.Fatalf("not set up: %d", c)
	}
	if seen != "" {
		t.Fatal("nothing may be sent when the voice is not set up")
	}
	for out, want := range map[string]int{
		`{"error":{"code":"rate_limited","message":"quota used"}}`: 429,
		`{"error":{"code":"unauthorized","message":"bad key"}}`:    502,
	} {
		w := do(remoteServer(t, true, out, &seen), "POST", "/api/voice/speak", `{"text":"Hi."}`)
		if w.Code != want || strings.Contains(w.Body.String(), "sk-") {
			t.Errorf("%s: %d %s", out, w.Code, w.Body)
		}
	}
}

// TestSpeakNeedsRemoteVoice checks that a non-remote choice is refused.
func TestSpeakNeedsRemoteVoice(t *testing.T) {
	mux, _ := voiceServer(t, []byte("module"))
	if c := do(mux, "POST", "/api/voice/speak", `{"text":"Hi."}`).Code; c != 409 {
		t.Fatalf("got %d", c)
	}
}

// TestPutRemoteVoice checks saving answers with the voice view and never the key.
func TestPutRemoteVoice(t *testing.T) {
	var seen string
	mux := remoteServer(t, true, "", &seen)
	w := do(mux, "PUT", "/api/voice/plugins/r/remote", `{"values":{"api_key":"sk-secret-1"},"consent":true}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "sk-secret-1") || !strings.Contains(w.Body.String(), `"remote"`) {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if c := do(mux, "PUT", "/api/voice/plugins/zzz/remote", `{"consent":true}`).Code; c != 404 {
		t.Fatalf("unknown: %d", c)
	}
	if c := do(mux, "PUT", "/api/voice/plugins/r/remote", `{"values":{"other":"x"}}`).Code; c != 400 {
		t.Fatalf("undeclared setting: %d", c)
	}
}

// TestListRemoteVoices checks that listed voices are cleaned, bad ids dropped,
// the list needs a ready plugin, and an account voice id can be chosen.
func TestListRemoteVoices(t *testing.T) {
	var seen string
	out := `{"voices":[{"id":"Good1234567","label":"Ann\u0007 (UK)","gender":"f","language":"en"},{"id":"../bad","label":"x"}]}`
	mux := remoteServer(t, true, out, &seen)
	rec := do(mux, "GET", "/api/voice/plugins/r/voices?search=an", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Good1234567") || strings.Contains(rec.Body.String(), "bad") || strings.Contains(rec.Body.String(), "\\u0007") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	mux = remoteServer(t, true, "", &seen)
	if c := do(mux, "POST", "/api/voice/speak", `{"text":"Hi.","plugin":"r","voice":"Good1234567"}`).Code; c != 200 {
		t.Fatalf("account voice id refused: %d", c)
	}
	if c := do(mux, "POST", "/api/voice/speak", `{"text":"Hi.","plugin":"r","voice":"a/b"}`).Code; c != 400 {
		t.Fatalf("odd voice id accepted: %d", c)
	}
	if c := do(remoteServer(t, false, out, &seen), "GET", "/api/voice/plugins/r/voices", "").Code; c != 409 {
		t.Fatalf("not set up: %d", c)
	}
}
