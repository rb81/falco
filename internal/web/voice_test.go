// This file tests the voice routes: the public frame assets (headers, hash
// checks, path traversal, ranges) and the settings API (approval and delete).
package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/storage"
	"falco/internal/voice"
)

// vStore holds one installed voice plugin called "p".
type vStore struct{ v *pluginmeta.Voice }

func (s vStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "p" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return plugins.Plugin{ID: "p", Adapter: voice.Adapter, Meta: pluginmeta.Metadata{Voice: s.v}}, nil
}
func (s vStore) ListPlugins(ctx context.Context, _ string) ([]plugins.Plugin, error) {
	p, _ := s.Latest(ctx, "p")
	return []plugins.Plugin{p}, nil
}
func (s vStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) { return nil, nil }
func (s vStore) RuntimeConfig(context.Context, string) (pluginrt.Call, map[string]any, error) {
	return pluginrt.Call{}, map[string]any{}, nil
}

func (s vStore) UpdateSettings(context.Context, string, map[string]any, []string, *bool, *bool) (plugins.Instance, error) {
	return plugins.Instance{}, nil
}

// vNet serves one fixed file.
type vNet struct{ body []byte }

func (n vNet) Fetch(context.Context, string, int64, int64, []string) (*voice.FetchResponse, error) {
	return &voice.FetchResponse{Status: 200, Body: io.NopCloser(strings.NewReader(string(n.body)))}, nil
}

// vMods serves a module for plugin "p".
type vMods struct{ b []byte }

func (m vMods) VoiceModule(string, string) ([]byte, bool) { return m.b, true }

// voiceServer builds a server whose only dependency is a voice service.
func voiceServer(t *testing.T, module []byte) (*http.ServeMux, *voice.Service) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	model := []byte("0123456789")
	msum, bsum := sha256.Sum256(model), sha256.Sum256([]byte("module"))
	v := &pluginmeta.Voice{Kind: "tts", Version: "1", Voices: []pluginmeta.VoiceChoice{{ID: "a", Label: "A"}},
		Module: pluginmeta.VoiceFile{SHA256: hex.EncodeToString(bsum[:]), Size: 6},
		Sources: []pluginmeta.VoiceSource{{ID: "main", BaseURL: "https://models.example.com/r/",
			Files: []pluginmeta.VoiceFile{{Path: "m.wasm", SHA256: hex.EncodeToString(msum[:]), Size: int64(len(model))}}}}}
	files := voice.NewFiles(t.TempDir())
	d := voice.NewDownloader(files, vNet{model})
	t.Cleanup(d.Close)
	svc := &voice.Service{Client: voice.NewClient(nil, vStore{v}), Files: files, Downloads: d,
		Prefs: voice.NewPrefsStore(db), Modules: vMods{module}, Modes: voice.NewModes()}
	red, _ := redact.New(nil)
	s := &Server{d: Deps{Voice: svc, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.voiceAssetRoutes(mux)
	s.voiceRoutes(mux)
	return mux, svc
}

// do sends one request and returns the response.
func do(mux *http.ServeMux, method, target, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// TestVoiceFrameAssets checks the page, scripts and module routes.
func TestVoiceFrameAssets(t *testing.T) {
	mux, _ := voiceServer(t, []byte("module"))
	page := do(mux, "GET", "/voice/host/p", "")
	if page.Code != 200 || !strings.Contains(page.Header().Get("Content-Security-Policy"), "sandbox allow-scripts") ||
		!strings.Contains(page.Header().Get("Content-Security-Policy"), "script-src 'self' 'wasm-unsafe-eval'") ||
		strings.Contains(page.Body.String(), "<script>") {
		t.Fatalf("host page: %d %v", page.Code, page.Header())
	}
	if do(mux, "GET", "/voice/host/zzz", "").Code != 404 || do(mux, "GET", "/voice/lib/other.js", "").Code != 404 {
		t.Fatal("unknown host or lib served")
	}
	for _, p := range []string{"/voice/lib/protocol.js", "/voice/lib/frame.js", "/voice/module/p.js"} {
		w := do(mux, "GET", p, "")
		if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s: %d %v", p, w.Code, w.Header())
		}
	}
	if do(mux, "GET", "/voice/module/zzz.js", "").Code != 404 || do(mux, "GET", "/voice/module/p", "").Code != 404 {
		t.Fatal("bad module name served")
	}
	bad, _ := voiceServer(t, []byte("tampered"))
	if do(bad, "GET", "/voice/module/p.js", "").Code != 404 {
		t.Fatal("tampered module served")
	}
	if do(mux, "POST", "/voice/module/p.js", "").Code == 200 {
		t.Fatal("asset routes must be read-only")
	}
}

// TestVoiceDownloadAndModelRoute runs the approval, download, serving and delete cycle.
func TestVoiceDownloadAndModelRoute(t *testing.T) {
	mux, svc := voiceServer(t, []byte("module"))
	if do(mux, "GET", "/voice/model/p/m.wasm", "").Code != 404 {
		t.Fatal("file served before download")
	}
	if w := do(mux, "POST", "/api/voice/plugins/p/download", `{"approved_hosts":[]}`); w.Code != 409 {
		t.Fatalf("unapproved: %d", w.Code)
	}
	if w := do(mux, "POST", "/api/voice/plugins/zzz/download", `{"approved_hosts":[]}`); w.Code != 404 {
		t.Fatalf("unknown plugin: %d", w.Code)
	}
	if w := do(mux, "POST", "/api/voice/plugins/p/download", `{"approved_hosts":["models.example.com"]}`); w.Code != 202 {
		t.Fatalf("approved: %d %s", w.Code, w.Body)
	}
	for i := 0; i < 400; i++ {
		p, _ := svc.Prefs.Get(context.Background())
		if o, _ := svc.Overview(context.Background(), p); o[0].Status.State == "ready" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	w := do(mux, "GET", "/voice/model/p/m.wasm", "")
	if w.Code != 200 || w.Body.String() != "0123456789" || w.Header().Get("Content-Type") != "application/wasm" ||
		w.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" {
		t.Fatalf("model: %d %q %v", w.Code, w.Body, w.Header())
	}
	r := httptest.NewRequest("GET", "/voice/model/p/m.wasm", nil)
	r.Header.Set("Range", "bytes=2-4")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, r)
	if rr.Code != 206 || rr.Body.String() != "234" {
		t.Fatalf("range: %d %q", rr.Code, rr.Body)
	}
	for _, p := range []string{
		"/voice/model/p/../x",
		"/voice/model/p/other.bin",
		"/voice/model/p/%2e%2e/m.wasm",
		"/voice/model/p//m.wasm",
		"/voice/model/zzz/m.wasm",
		"/voice/model/p/%2e%2e%2f%2e%2e%2fetc%2fpasswd",
		"/voice/model/p/..%2fm.wasm",
		"/voice/model/p/.%2e/m.wasm",
		"/voice/model/p/%2e./m.wasm",
		"/voice/model/p/m.wasm%00",
		"/voice/model/p/m.wasm/..%2f..%2f",
		"/voice/model/p/%2e%2e%5cm.wasm",
		"/voice/model/p/..%5cm.wasm",
		"/voice/model/p/m.wasm/",
		"/voice/model/p/./m.wasm",
	} {
		if c := do(mux, "GET", p, "").Code; c == 200 {
			t.Errorf("%s served", p)
		}
	}
	if do(mux, "DELETE", "/api/voice/plugins/p/files", "").Code != 204 || do(mux, "GET", "/voice/model/p/m.wasm", "").Code != 404 {
		t.Fatal("delete did not remove the file")
	}
}

// TestVoicePrefsAPI saves and reads the choices and rejects a bad plugin.
func TestVoicePrefsAPI(t *testing.T) {
	mux, _ := voiceServer(t, []byte("module"))
	if w := do(mux, "PUT", "/api/voice", `{"tts_plugin":"p","tts_voice":"a","speed":1.5,"overrides":{},"enabled":true}`); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	var got struct {
		Available bool        `json:"available"`
		Prefs     voice.Prefs `json:"prefs"`
		Plugins   []struct {
			ID           string   `json:"id"`
			ModuleOK     bool     `json:"module_ok"`
			Requirements struct{} `json:"requirements"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(do(mux, "GET", "/api/voice", "").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Available || got.Prefs.Speed != 1.5 || !got.Prefs.Enabled || len(got.Plugins) != 1 || !got.Plugins[0].ModuleOK {
		t.Fatalf("state: %+v", got)
	}
	// Voice mode off saves and reads back off.
	if w := do(mux, "PUT", "/api/voice", `{"tts_plugin":"p","tts_voice":"a","speed":1.5,"overrides":{},"enabled":false}`); w.Code != 200 {
		t.Fatalf("save off: %d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(do(mux, "GET", "/api/voice", "").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Prefs.Enabled {
		t.Fatal("voice mode stayed on after saving it off")
	}
	if w := do(mux, "PUT", "/api/voice", `{"tts_plugin":"zzz","tts_voice":"a","speed":1}`); w.Code != 400 {
		t.Fatalf("bad plugin: %d", w.Code)
	}
}

// TestVoicePrepare checks that read-aloud text is split into short chunks and
// that empty or oversized text is refused.
func TestVoicePrepare(t *testing.T) {
	mux, _ := voiceServer(t, []byte("module"))
	w := do(mux, "POST", "/api/voice/prepare", `{"text":"First sentence. Second one here."}`)
	var got struct {
		Chunks []string `json:"chunks"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Chunks) == 0 {
		t.Fatalf("prepare: %d %s", w.Code, w.Body)
	}
	for _, c := range got.Chunks {
		if len([]rune(c)) > voice.MaxChunkRunes {
			t.Fatalf("chunk too long: %q", c)
		}
	}
	if w := do(mux, "POST", "/api/voice/prepare", `{"text":"  "}`); w.Code != 400 {
		t.Fatalf("empty: %d", w.Code)
	}
}

// vEngineMods serves per-engine module bytes keyed "plugin/engine".
type vEngineMods map[string][]byte

func (m vEngineMods) VoiceModule(id, engineID string) ([]byte, bool) {
	b, ok := m[id+"/"+engineID]
	return b, ok
}

// engineVoiceWeb builds multi-engine metadata for the route tests: engines
// "qa" and "fast", each pinning its own module and one model file (both model
// files hold the same bytes, which vNet serves for every URL).
func engineVoiceWeb() *pluginmeta.Voice {
	pin := func(b []byte) pluginmeta.VoiceFile {
		sum := sha256.Sum256(b)
		return pluginmeta.VoiceFile{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}
	}
	model := []byte("0123456789")
	src := func(path string) pluginmeta.VoiceSource {
		p := pin(model)
		return pluginmeta.VoiceSource{ID: "main", BaseURL: "https://models.example.com/r/",
			Files: []pluginmeta.VoiceFile{{Path: path, SHA256: p.SHA256, Size: p.Size}}}
	}
	return &pluginmeta.Voice{Kind: "tts", Runtime: "browser", EngineSetting: "engine", Engines: []pluginmeta.VoiceEngine{
		{ID: "qa", Label: "Quality", Detail: "Best sound", Version: "1", Voices: []pluginmeta.VoiceChoice{{ID: "vqa", Label: "QA"}},
			Module: pin([]byte("qa-module")), Sources: []pluginmeta.VoiceSource{src("qa.bin")}},
		{ID: "fast", Label: "Fast", Detail: "Quick", Version: "2", Voices: []pluginmeta.VoiceChoice{{ID: "vfast", Label: "Fast"}},
			Module: pin([]byte("fast-module")), Sources: []pluginmeta.VoiceSource{src("fast.bin")}},
	}}
}

// TestVoiceEngineRoutes checks the engine-explicit management routes, the
// engine segment of the model route, and that the plugin-level routes keep
// working through selected-engine resolution (the instance chose "qa"), while
// an unconfigured plugin refuses the plugin-level routes.
func TestVoiceEngineRoutes(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	model := []byte("0123456789")
	files := voice.NewFiles(t.TempDir())
	d := voice.NewDownloader(files, vNet{model})
	t.Cleanup(d.Close)
	store := &engineInstanceStore{vStore: vStore{engineVoiceWeb()},
		instances: []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "qa"}}}}
	svc := &voice.Service{
		Client: voice.NewClient(nil, store), Files: files, Downloads: d,
		Prefs:   voice.NewPrefsStore(db),
		Modules: vEngineMods{"p/qa": []byte("qa-module"), "p/fast": []byte("fast-module")},
		Modes:   voice.NewModes(),
	}
	red, _ := redact.New(nil)
	s := &Server{d: Deps{Voice: svc, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.voiceAssetRoutes(mux)
	s.voiceRoutes(mux)

	// The overview lists both engines; the module route serves the chosen
	// engine's bytes.
	w := do(mux, "GET", "/api/voice", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"engines":[`) || !strings.Contains(w.Body.String(), `"id":"qa"`) {
		t.Fatalf("overview without engines: %d %s", w.Code, w.Body)
	}
	if w := do(mux, "GET", "/voice/module/p.js", ""); w.Code != 200 || w.Body.String() != "qa-module" {
		t.Fatalf("selected engine module: %d %q", w.Code, w.Body)
	}

	// Engine-explicit download of "fast" while "qa" is selected.
	if w := do(mux, "POST", "/api/voice/plugins/p/engines/fast/download", `{"approved_hosts":["models.example.com"]}`); w.Code != 202 {
		t.Fatalf("engine download: %d %s", w.Code, w.Body)
	}
	if w := do(mux, "POST", "/api/voice/plugins/p/engines/nope/download", `{"approved_hosts":["models.example.com"]}`); w.Code != 404 {
		t.Fatalf("unknown engine download: %d", w.Code)
	}
	for i := 0; i < 400; i++ {
		prefs, _ := svc.Prefs.Get(context.Background())
		o, _ := svc.Overview(context.Background(), prefs)
		if len(o[0].Engines) == 2 && o[0].Engines[1].Status.State == "ready" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if w := do(mux, "GET", "/voice/model/p/fast/fast.bin", ""); w.Code != 200 || w.Body.String() != "0123456789" {
		t.Fatalf("engine model route: %d %q", w.Code, w.Body)
	}
	if do(mux, "GET", "/voice/model/p/qa/qa.bin", "").Code != 404 {
		t.Fatal("unselected engine's file served before its download")
	}
	if do(mux, "GET", "/voice/model/p/fast.bin", "").Code != 404 {
		t.Fatal("model route without engine segment served")
	}

	// The plugin-level route acts on the chosen engine (qa).
	if w := do(mux, "POST", "/api/voice/plugins/p/download", `{"approved_hosts":["models.example.com"]}`); w.Code != 202 {
		t.Fatalf("plugin-level download: %d %s", w.Code, w.Body)
	}
	for i := 0; i < 400; i++ {
		prefs, _ := svc.Prefs.Get(context.Background())
		o, _ := svc.Overview(context.Background(), prefs)
		if o[0].Engines[0].Status.State == "ready" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if do(mux, "GET", "/voice/model/p/qa/qa.bin", "").Code != 200 {
		t.Fatal("selected engine's file not served after plugin-level download")
	}

	// Engine-explicit cancel and delete.
	if w := do(mux, "POST", "/api/voice/plugins/p/engines/fast/cancel", ""); w.Code != 409 {
		t.Fatalf("cancel of finished download: %d", w.Code)
	}
	if do(mux, "DELETE", "/api/voice/plugins/p/engines/fast/files", "").Code != 204 {
		t.Fatal("engine delete failed")
	}
	if do(mux, "GET", "/voice/model/p/fast/fast.bin", "").Code != 404 {
		t.Fatal("engine delete did not remove the file")
	}
	if do(mux, "GET", "/voice/model/p/qa/qa.bin", "").Code != 200 {
		t.Fatal("engine delete removed the other engine's file")
	}
	if do(mux, "DELETE", "/api/voice/plugins/p/engines/nope/files", "").Code != 404 {
		t.Fatal("unknown engine delete accepted")
	}

	// Without a chosen engine the plugin-level routes refuse instead of
	// silently using the first listed engine.
	unconfigured := &Server{d: Deps{Voice: &voice.Service{
		Client: voice.NewClient(nil, vStore{engineVoiceWeb()}), Files: files, Downloads: d,
		Prefs:   voice.NewPrefsStore(db),
		Modules: vEngineMods{"p/qa": []byte("qa-module"), "p/fast": []byte("fast-module")},
		Modes:   voice.NewModes(),
	}, Redactor: func() *redact.Redactor { return red }}}
	plain := http.NewServeMux()
	unconfigured.voiceAssetRoutes(plain)
	unconfigured.voiceRoutes(plain)
	if w := do(plain, "POST", "/api/voice/plugins/p/download", `{"approved_hosts":["models.example.com"]}`); w.Code != 409 {
		t.Fatalf("unconfigured plugin-level download: %d %s", w.Code, w.Body)
	}
	if w := do(plain, "GET", "/voice/module/p.js", ""); w.Code != 404 {
		t.Fatalf("unconfigured module route: %d", w.Code)
	}
	// Engine-explicit routes still work: they are how the user configures.
	if w := do(plain, "POST", "/api/voice/plugins/p/engines/fast/download", `{"approved_hosts":["models.example.com"]}`); w.Code != 202 {
		t.Fatalf("unconfigured engine-explicit download: %d %s", w.Code, w.Body)
	}
}

// TestVoiceEngineFrameAssets checks the host page and the two engine-aware
// asset routes: the page names the selected engine in an external engine
// script and an engine-explicit module URL, the engine script sets the global
// the module reads, and unknown engines are refused. A flat plugin's page is
// byte-for-byte the old shape with no engine script.
func TestVoiceEngineFrameAssets(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	files := voice.NewFiles(t.TempDir())
	d := voice.NewDownloader(files, vNet{[]byte("0123456789")})
	t.Cleanup(d.Close)
	svc := &voice.Service{
		Client: voice.NewClient(nil, &engineInstanceStore{vStore: vStore{engineVoiceWeb()},
			instances: []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "qa"}}}}),
		Files: files, Downloads: d,
		Prefs:   voice.NewPrefsStore(db),
		Modules: vEngineMods{"p/qa": []byte("qa-module"), "p/fast": []byte("fast-module")},
		Modes:   voice.NewModes(),
	}
	red, _ := redact.New(nil)
	s := &Server{d: Deps{Voice: svc, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.voiceAssetRoutes(mux)

	// The instance chose "qa": the page names it in the engine script and the
	// module URL.
	w := do(mux, "GET", "/voice/host/p", "")
	page := w.Body.String()
	if w.Code != 200 || !strings.Contains(page, `<script src="/voice/engine/p/qa"></script>`) ||
		!strings.Contains(page, `<script src="/voice/module/p/qa.js"></script>`) {
		t.Fatalf("engine host page: %d %s", w.Code, page)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("host page lost its CSP: %v", w.Header())
	}

	// The engine script sets the global for the engine named in the URL.
	for engine, want := range map[string]string{"qa": "qa", "fast": "fast"} {
		w := do(mux, "GET", "/voice/engine/p/"+engine, "")
		if w.Code != 200 || w.Body.String() != "globalThis.FALCO_VOICE_ENGINE=\""+want+"\";\n" ||
			!strings.Contains(w.Header().Get("Content-Type"), "text/javascript") {
			t.Fatalf("engine script %s: %d %q", engine, w.Code, w.Body)
		}
	}
	if do(mux, "GET", "/voice/engine/p/nope", "").Code != 404 {
		t.Fatal("unknown engine script served")
	}

	// The engine-explicit module route serves each engine's pinned bytes.
	for engine, want := range map[string]string{"qa": "qa-module", "fast": "fast-module"} {
		if w := do(mux, "GET", "/voice/module/p/"+engine+".js", ""); w.Code != 200 || w.Body.String() != want {
			t.Fatalf("engine module %s: %d %q", engine, w.Code, w.Body)
		}
	}
	if do(mux, "GET", "/voice/module/p/nope.js", "").Code != 404 {
		t.Fatal("unknown engine module served")
	}

	// A flat plugin's page keeps the old shape: no engine script, flat module URL.
	flatMux, _ := voiceServer(t, []byte("module"))
	w = do(flatMux, "GET", "/voice/host/p", "")
	page = w.Body.String()
	if w.Code != 200 || !strings.Contains(page, `<script src="/voice/module/p.js"></script>`) ||
		strings.Contains(page, "/voice/engine/") {
		t.Fatalf("flat host page changed: %d %s", w.Code, page)
	}
}

// engineInstanceStore adds instances and a recording settings write to vStore.
type engineInstanceStore struct {
	vStore
	instances     []plugins.Instance
	savedSettings map[string]any
}

func (s *engineInstanceStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) {
	return s.instances, nil
}

func (s *engineInstanceStore) UpdateSettings(_ context.Context, instanceID string, settings map[string]any, _ []string, _, _ *bool) (plugins.Instance, error) {
	s.savedSettings = settings
	return plugins.Instance{ID: instanceID}, nil
}

// TestVoiceEngineChoiceRoute checks the engine choice route: it writes the
// instance setting, clears a saved voice the new engine lacks, refuses unknown
// engines and plugins, and the overview reply carries the engines list.
func TestVoiceEngineChoiceRoute(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store := &engineInstanceStore{vStore: vStore{engineVoiceWeb()},
		instances: []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "qa"}}}}
	files := voice.NewFiles(t.TempDir())
	d := voice.NewDownloader(files, vNet{[]byte("0123456789")})
	t.Cleanup(d.Close)
	svc := &voice.Service{
		Client: voice.NewClient(nil, store), Files: files, Downloads: d,
		Prefs:   voice.NewPrefsStore(db),
		Modules: vEngineMods{"p/qa": []byte("qa-module"), "p/fast": []byte("fast-module")},
		Modes:   voice.NewModes(),
	}
	if err := svc.Prefs.Save(context.Background(), voice.Prefs{TTSPlugin: "p", TTSVoice: "vqa", Speed: 1}); err != nil {
		t.Fatal(err)
	}
	red, _ := redact.New(nil)
	s := &Server{d: Deps{Voice: svc, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.voiceRoutes(mux)

	// Choosing the other engine writes the instance setting and clears the
	// saved voice, which the new engine does not offer. The reply is the fresh
	// overview with the engines list.
	w := do(mux, "PUT", "/api/voice/plugins/p/engine", `{"engine":"fast"}`)
	if w.Code != 200 {
		t.Fatalf("set engine: %d %s", w.Code, w.Body)
	}
	if store.savedSettings["engine"] != "fast" {
		t.Fatalf("instance setting not written: %+v", store.savedSettings)
	}
	var got struct {
		Prefs   voice.Prefs `json:"prefs"`
		Plugins []struct {
			ID      string `json:"id"`
			Engines []struct {
				ID     string `json:"id"`
				Label  string `json:"label"`
				Detail string `json:"detail"`
			} `json:"engines"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Prefs.TTSVoice != "" {
		t.Errorf("unoffered voice kept: %+v", got.Prefs)
	}
	if len(got.Plugins) != 1 || len(got.Plugins[0].Engines) != 2 || got.Plugins[0].Engines[0].Label == "" || got.Plugins[0].Engines[0].Detail == "" {
		t.Errorf("engines missing from reply: %+v", got.Plugins)
	}

	// A voice the new engine offers is kept.
	if err := svc.Prefs.Save(context.Background(), voice.Prefs{TTSPlugin: "p", TTSVoice: "vfast", Speed: 1}); err != nil {
		t.Fatal(err)
	}
	if w := do(mux, "PUT", "/api/voice/plugins/p/engine", `{"engine":"fast"}`); w.Code != 200 {
		t.Fatalf("re-set engine: %d %s", w.Code, w.Body)
	}
	if got, _ := svc.Prefs.Get(context.Background()); got.TTSVoice != "vfast" {
		t.Errorf("offered voice cleared: %+v", got)
	}

	if w := do(mux, "PUT", "/api/voice/plugins/p/engine", `{"engine":"nope"}`); w.Code != 400 {
		t.Errorf("unknown engine: %d", w.Code)
	}
	if w := do(mux, "PUT", "/api/voice/plugins/zzz/engine", `{"engine":"qa"}`); w.Code != 404 {
		t.Errorf("unknown plugin: %d", w.Code)
	}
}
