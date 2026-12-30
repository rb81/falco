// This file tests the multi-engine voice behavior: engine resolution, module
// serving per selected engine, per-engine downloads and files, the overview's
// engine list, strict voice validation and prepare per selected engine.
package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/storage"
)

// engineVoice builds multi-engine test metadata: two tts engines, "qa" and
// "fast", each with its own module pin, voice and one source file. Both use
// the source id "main" (an override then applies to both, as documented).
func engineVoice() *pluginmeta.Voice {
	pin := func(b []byte) pluginmeta.VoiceFile {
		sum := sha256.Sum256(b)
		return pluginmeta.VoiceFile{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}
	}
	src := func(path string, b []byte) pluginmeta.VoiceSource {
		p := pin(b)
		return pluginmeta.VoiceSource{ID: "main", BaseURL: "https://models.example.com/r/", Licence: "MIT", Version: "1",
			Files: []pluginmeta.VoiceFile{{Path: path, SHA256: p.SHA256, Size: p.Size}}}
	}
	return &pluginmeta.Voice{
		Kind: "tts", Runtime: "browser", EngineSetting: "engine",
		Engines: []pluginmeta.VoiceEngine{
			{ID: "qa", Label: "Quality", Detail: "Best sound", Version: "1.0.0", Prepare: true,
				Voices: []pluginmeta.VoiceChoice{{ID: "vqa", Label: "QA voice", Language: "en-US"}},
				Module: pin([]byte("qa-module")), Sources: []pluginmeta.VoiceSource{src("qa.bin", []byte("qa-model"))}},
			{ID: "fast", Label: "Fast", Detail: "Quick", Version: "1.0.1",
				Voices: []pluginmeta.VoiceChoice{{ID: "vfast", Label: "Fast voice", Language: "en-US"}},
				Module: pin([]byte("fast-module")), Sources: []pluginmeta.VoiceSource{src("fast.bin", []byte("fast-model"))}},
		},
	}
}

// engineStore serves the multi-engine plugin "p" with configurable instances.
type engineStore struct {
	voice     *pluginmeta.Voice
	instances []plugins.Instance
}

func (s engineStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "p" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return plugins.Plugin{ID: "p", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: s.voice}}, nil
}

func (s engineStore) ListPlugins(ctx context.Context, _ string) ([]plugins.Plugin, error) {
	p, _ := s.Latest(ctx, "p")
	return []plugins.Plugin{p}, nil
}

func (s engineStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) {
	return s.instances, nil
}

func (s engineStore) RuntimeConfig(context.Context, string) (pluginrt.Call, map[string]any, error) {
	return pluginrt.Call{}, map[string]any{}, nil
}

func (s engineStore) UpdateSettings(context.Context, string, map[string]any, []string, *bool, *bool) (plugins.Instance, error) {
	return plugins.Instance{}, nil
}

// engineService builds a service over the multi-engine plugin with the given
// instances and module bytes keyed "p/<engine>".
func engineService(t *testing.T, instances []plugins.Instance, modules map[string][]byte, net *fakeNet) *Service {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	files := NewFiles(t.TempDir())
	d := NewDownloader(files, net)
	t.Cleanup(func() { d.Close() })
	return &Service{
		Client: NewClient(&fakeEngine{}, engineStore{voice: engineVoice(), instances: instances}),
		Files:  files, Downloads: d, Prefs: NewPrefsStore(db), Modules: mods(modules), Modes: NewModes(),
	}
}

// TestSelectedEngine checks the resolution rule: flat plugins have no engine,
// a multi-engine plugin uses the first enabled instance's setting, and no
// valid setting means ErrNotConfigured — never a silent fallback to the
// first listed engine.
func TestSelectedEngine(t *testing.T) {
	ctx := context.Background()
	flat := plugins.Plugin{ID: "p", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: voiceFor(nil)}}
	c := NewClient(&fakeEngine{}, engineStore{voice: voiceFor(nil)})
	if id, err := c.SelectedEngine(ctx, flat); err != nil || id != "" {
		t.Fatalf("flat plugin engine = %q, %v", id, err)
	}
	cases := []struct {
		name      string
		instances []plugins.Instance
		want      string
		wantErr   error
	}{
		{"no instances", nil, "", ErrNotConfigured},
		{"setting selects fast", []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "fast"}}}, "fast", nil},
		{"unset refuses", []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{}}}, "", ErrNotConfigured},
		{"unknown refuses", []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "nope"}}}, "", ErrNotConfigured},
		{"disabled instance skipped", []plugins.Instance{
			{ID: "off", Enabled: false, Settings: map[string]any{"engine": "fast"}},
			{ID: "on", Enabled: true, Settings: map[string]any{"engine": "fast"}},
		}, "fast", nil},
		{"first enabled instance decides", []plugins.Instance{
			{ID: "a", Enabled: true, Settings: map[string]any{}},
			{ID: "b", Enabled: true, Settings: map[string]any{"engine": "fast"}},
		}, "", ErrNotConfigured},
		{"no enabled instance", []plugins.Instance{{ID: "off", Enabled: false, Settings: map[string]any{"engine": "fast"}}}, "", ErrNotConfigured},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cl := NewClient(&fakeEngine{}, engineStore{voice: engineVoice(), instances: c.instances})
			p, err := cl.Plugin(ctx, "p", "")
			if err != nil {
				t.Fatal(err)
			}
			id, err := cl.SelectedEngine(ctx, p)
			if !errors.Is(err, c.wantErr) || id != c.want {
				t.Fatalf("SelectedEngine = %q, %v; want %q, %v", id, err, c.want, c.wantErr)
			}
		})
	}
}

// TestModuleServesSelectedEngine checks that the module route's bytes follow
// the selected engine and are verified against that engine's pin.
func TestModuleServesSelectedEngine(t *testing.T) {
	ctx := context.Background()
	mods := map[string][]byte{"p/qa": []byte("qa-module"), "p/fast": []byte("fast-module")}
	net := &fakeNet{data: map[string][]byte{}}
	s := engineService(t, []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "fast"}}}, mods, net)
	if b, err := s.Module(ctx, "p"); err != nil || string(b) != "fast-module" {
		t.Fatalf("selected engine module: %q, %v", b, err)
	}
	s2 := engineService(t, []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "qa"}}}, mods, net)
	if b, err := s2.Module(ctx, "p"); err != nil || string(b) != "qa-module" {
		t.Fatalf("qa module: %q, %v", b, err)
	}
	bad := engineService(t, []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "qa"}}},
		map[string][]byte{"p/qa": []byte("tampered"), "p/fast": []byte("fast-module")}, net)
	if _, err := bad.Module(ctx, "p"); !errors.Is(err, ErrModule) {
		t.Fatalf("tampered selected engine module: %v", err)
	}
	// The unselected engine's tampered module does not affect serving.
	mixed := engineService(t, []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "fast"}}},
		map[string][]byte{"p/qa": []byte("tampered"), "p/fast": []byte("fast-module")}, net)
	if b, err := mixed.Module(ctx, "p"); err != nil || string(b) != "fast-module" {
		t.Fatalf("unselected tamper affected serving: %q, %v", b, err)
	}
}

// TestOverviewListsEngines checks the additive engines list and that the
// top-level fields repeat the selected engine's view.
func TestOverviewListsEngines(t *testing.T) {
	ctx := context.Background()
	mods := map[string][]byte{"p/qa": []byte("qa-module"), "p/fast": []byte("fast-module")}
	net := &fakeNet{data: map[string][]byte{
		"https://models.example.com/r/qa.bin":   []byte("qa-model"),
		"https://models.example.com/r/fast.bin": []byte("fast-model"),
	}}
	s := engineService(t, []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "fast"}}}, mods, net)
	list, err := s.Overview(ctx, Prefs{})
	if err != nil || len(list) != 1 {
		t.Fatalf("overview: %v", err)
	}
	p := list[0]
	if len(p.Engines) != 2 || p.Engines[0].ID != "qa" || p.Engines[1].ID != "fast" {
		t.Fatalf("engines list: %+v", p.Engines)
	}
	if p.Engines[0].Label != "Quality" || p.Engines[0].Detail != "Best sound" || !p.Engines[0].ModuleOK || !p.Engines[1].ModuleOK {
		t.Fatalf("engine info: %+v", p.Engines)
	}
	// Top-level fields repeat the selected engine (fast).
	if p.Version != "1.0.1" || len(p.Voices) != 1 || p.Voices[0].ID != "vfast" || !p.ModuleOK {
		t.Fatalf("top-level selected view: %+v", p)
	}
	// Download the fast engine's model: only its status changes.
	if err := s.StartEngineDownload(ctx, "p", "fast", []string{"models.example.com"}); err != nil {
		t.Fatal(err)
	}
	waitModel(t, s, "fast")
	list, _ = s.Overview(ctx, Prefs{})
	p = list[0]
	if p.Engines[1].Status.State != "ready" || p.Engines[0].Status.State != "none" {
		t.Fatalf("per-engine status: %+v", p.Engines)
	}
	if p.Status.State != "ready" {
		t.Fatalf("top-level status should follow the selected engine: %+v", p.Status)
	}
}

// waitModel polls until one engine's download leaves the running states.
func waitModel(t *testing.T, s *Service, engineID string) Status {
	t.Helper()
	p, err := s.Client.Plugin(context.Background(), "p", "")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := ModelFor(p.Meta.Voice, engineID)
	for i := 0; i < 500; i++ {
		if st := s.Downloads.Status("p", m); st.State != "downloading" && st.State != "queued" {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("download did not finish")
	return Status{}
}

// TestEngineDownloadsAreIndependent checks per-engine cache directories,
// asset serving with the engine segment, and per-engine deletion.
func TestEngineDownloadsAreIndependent(t *testing.T) {
	ctx := context.Background()
	net := &fakeNet{data: map[string][]byte{
		"https://models.example.com/r/qa.bin":   []byte("qa-model"),
		"https://models.example.com/r/fast.bin": []byte("fast-model"),
	}}
	s := engineService(t, nil, map[string][]byte{}, net)
	for _, e := range []string{"qa", "fast"} {
		if err := s.StartEngineDownload(ctx, "p", e, []string{"models.example.com"}); err != nil {
			t.Fatal(err)
		}
		waitModel(t, s, e)
	}
	root := s.Files.root
	for _, e := range []struct{ engine, file, want string }{{"qa", "qa.bin", "qa-model"}, {"fast", "fast.bin", "fast-model"}} {
		p := filepath.Join(root, "p", e.engine, map[string]string{"qa": "1.0.0", "fast": "1.0.1"}[e.engine], e.file)
		b, err := os.ReadFile(p)
		if err != nil || string(b) != e.want {
			t.Fatalf("cached file %s: %q, %v", p, b, err)
		}
	}
	// Asset serving takes the engine as the first rest segment.
	f, _, err := s.Asset(ctx, "p", "fast/fast.bin")
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	n, _ := f.Read(b)
	f.Close()
	if string(b[:n]) != "fast-model" {
		t.Fatalf("asset bytes: %q", b[:n])
	}
	if _, _, err := s.Asset(ctx, "p", "qa.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing engine segment accepted: %v", err)
	}
	if _, _, err := s.Asset(ctx, "p", "nope/qa.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown engine accepted: %v", err)
	}
	// Deleting one engine's files leaves the other's alone.
	if err := s.DeleteEngineFiles(ctx, "p", "fast"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "p", "fast")); !os.IsNotExist(err) {
		t.Fatalf("fast engine files not deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "p", "qa", "1.0.0", "qa.bin")); err != nil {
		t.Fatalf("qa engine files lost: %v", err)
	}
	// Unknown engine is refused everywhere.
	if err := s.StartEngineDownload(ctx, "p", "nope", []string{"models.example.com"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown engine download: %v", err)
	}
	if err := s.CancelEngineDownload(ctx, "p", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown engine cancel: %v", err)
	}
}

// TestModelKeysAreDistinct checks the queue key scheme: flat plugins keep
// their plugin-id key, engines add their id.
func TestModelKeysAreDistinct(t *testing.T) {
	flat := Model{}
	if flat.key("p") != "p" {
		t.Fatalf("flat key = %q", flat.key("p"))
	}
	eng := Model{Engine: "qa"}
	if eng.key("p") != "p/qa" || eng.key("p") == flat.key("p") {
		t.Fatalf("engine key = %q", eng.key("p"))
	}
	d := NewDownloader(NewFiles(t.TempDir()), &fakeNet{data: map[string][]byte{}})
	defer d.Close()
	if d.Active("p/qa") || d.Active("p") {
		t.Fatal("idle downloader reports active")
	}
	if err := d.Cancel("p/qa"); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("cancel on idle downloader: %v", err)
	}
}

// TestSavePrefsEngineVoice checks strict validation against the selected
// engine's voices and overrides across all engines' sources.
func TestSavePrefsEngineVoice(t *testing.T) {
	ctx := context.Background()
	net := &fakeNet{data: map[string][]byte{}}
	instances := []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "qa"}}}
	s := engineService(t, instances, map[string][]byte{}, net)
	if err := s.SavePrefs(ctx, Prefs{TTSPlugin: "p", TTSVoice: "vqa", Speed: 1}); err != nil {
		t.Fatalf("selected engine voice rejected: %v", err)
	}
	if err := s.SavePrefs(ctx, Prefs{TTSPlugin: "p", TTSVoice: "vfast", Speed: 1}); !errors.Is(err, ErrBadPrefs) {
		t.Fatalf("other engine's voice accepted: %v", err)
	}
	// Switching the instance's engine moves which voice is valid.
	s2 := engineService(t, []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "fast"}}}, map[string][]byte{}, net)
	if err := s2.SavePrefs(ctx, Prefs{TTSPlugin: "p", TTSVoice: "vfast", Speed: 1}); err != nil {
		t.Fatalf("new selected engine voice rejected: %v", err)
	}
	if err := s2.SavePrefs(ctx, Prefs{TTSPlugin: "p", TTSVoice: "vqa", Speed: 1}); !errors.Is(err, ErrBadPrefs) {
		t.Fatalf("old engine's voice accepted after switch: %v", err)
	}
	// Overrides name one engine's source by its full key; unknown keys are
	// refused, and a legacy bare id that several engines share is dropped.
	if err := s.SavePrefs(ctx, Prefs{Speed: 1, Overrides: map[string]string{"p/qa/main": "https://mirror.example.com/r/"}}); err != nil {
		t.Fatalf("known source override rejected: %v", err)
	}
	if err := s.SavePrefs(ctx, Prefs{Speed: 1, Overrides: map[string]string{"p/zzz": "https://mirror.example.com/r/"}}); !errors.Is(err, ErrBadPrefs) {
		t.Fatalf("unknown source override accepted: %v", err)
	}
	if err := s.SavePrefs(ctx, Prefs{Speed: 1, Overrides: map[string]string{"main": "https://mirror.example.com/r/"}}); err != nil {
		t.Fatalf("ambiguous legacy override not dropped: %v", err)
	}
	if got, _ := s.Prefs.Get(ctx); len(got.Overrides) != 0 {
		t.Fatalf("ambiguous legacy override kept: %+v", got.Overrides)
	}
}

// TestPrepareUsesSelectedEngine checks that the prepare operation follows the
// selected engine's prepare flag.
func TestPrepareUsesSelectedEngine(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{out: `{"chunks":["One."]}`}
	mk := func(engine string) *Client {
		return NewClient(eng, engineStore{voice: engineVoice(), instances: []plugins.Instance{
			{ID: "i", Enabled: true, Settings: map[string]any{"engine": engine}},
		}})
	}
	// qa declares prepare, fast does not.
	if _, who := mk("qa").Prepare(ctx, "p", "Hi."); who != "plugin" {
		t.Fatalf("qa prepare = %q, want plugin", who)
	}
	if _, who := mk("fast").Prepare(ctx, "p", "Hi."); who != "default" {
		t.Fatalf("fast prepare = %q, want default", who)
	}
}
