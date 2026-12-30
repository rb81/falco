// This file tests the voice service: module verification, preference checks,
// the approval-gated download, asset serving and deletion.
package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/storage"
)

// svcStore holds one TTS plugin ("p") and one STT plugin ("s").
type svcStore struct {
	fakeStore
	tts *pluginmeta.Voice
}

// Latest returns the plugin for the two known ids.
func (s svcStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	switch id {
	case "p":
		return plugins.Plugin{ID: "p", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: s.tts}}, nil
	case "s":
		return plugins.Plugin{ID: "s", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: &pluginmeta.Voice{Kind: "stt"}}}, nil
	}
	return plugins.Plugin{}, plugins.ErrNotFound
}

// ListPlugins returns both plugins.
func (s svcStore) ListPlugins(ctx context.Context, _ string) ([]plugins.Plugin, error) {
	a, _ := s.Latest(ctx, "p")
	b, _ := s.Latest(ctx, "s")
	return []plugins.Plugin{a, b}, nil
}

// mods serves fixed module bytes, keyed by plugin id or plugin/engine.
type mods map[string][]byte

// VoiceModule returns the bytes for a plugin id and engine id.
func (m mods) VoiceModule(id, engineID string) ([]byte, bool) {
	key := id
	if engineID != "" {
		key = id + "/" + engineID
	}
	b, ok := m[key]
	return b, ok
}

// newService builds a service over a real database and a fake network.
func newService(t *testing.T, module []byte) (*Service, *fakeNet, *pluginmeta.Voice) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	file := []byte("model bytes")
	v := voiceFor(map[string][]byte{"m.bin": file})
	v.Voices = []pluginmeta.VoiceChoice{{ID: "v1", Label: "One"}}
	sum := sha256.Sum256([]byte("module"))
	v.Module = pluginmeta.VoiceFile{SHA256: hex.EncodeToString(sum[:]), Size: int64(len("module"))}
	net := &fakeNet{data: map[string][]byte{"https://models.example.com/r/m.bin": file}}
	files := NewFiles(t.TempDir())
	d := NewDownloader(files, net)
	t.Cleanup(func() { d.Close() })
	return &Service{Client: NewClient(&fakeEngine{}, svcStore{tts: v}), Files: files, Downloads: d,
		Prefs: NewPrefsStore(db), Modules: mods{"p": module}, Modes: NewModes()}, net, v
}

// TestModuleIsVerified serves only a module that matches its pin.
func TestModuleIsVerified(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newService(t, []byte("module"))
	if b, err := s.Module(ctx, "p"); err != nil || string(b) != "module" {
		t.Fatalf("good module: %v", err)
	}
	if _, err := s.Module(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown plugin: %v", err)
	}
	bad, _, _ := newService(t, []byte("tampered"))
	if _, err := bad.Module(ctx, "p"); !errors.Is(err, ErrModule) {
		t.Fatalf("tampered module: %v", err)
	}
}

// TestSavePrefsChecksChoices rejects wrong kinds, voices and sources.
func TestSavePrefsChecksChoices(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newService(t, []byte("module"))
	ok := Prefs{TTSPlugin: "p", TTSVoice: "v1", STTPlugin: "s", Speed: 1.2, Overrides: map[string]string{"p/main": "https://mirror.example.com/r/"}}
	if err := s.SavePrefs(ctx, ok); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Prefs.Get(ctx); got.Speed != 1.2 || got.Overrides["p/main"] == "" {
		t.Fatalf("not saved: %+v", got)
	}
	bad := []Prefs{
		{TTSPlugin: "s", TTSVoice: "v1", Speed: 1},
		{TTSPlugin: "p", TTSVoice: "other", Speed: 1},
		{STTPlugin: "p", Speed: 1},
		{STTPlugin: "gone", Speed: 1},
		{Speed: 9},
		{Speed: 1, Overrides: map[string]string{"p/zzz": "https://x.example.com/"}},
		{Speed: 1, Overrides: map[string]string{"p/main": "http://insecure.example.com/"}},
	}
	for i, p := range bad {
		if err := s.SavePrefs(ctx, p); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

// TestDownloadServeDelete walks the whole cycle through the service.
func TestDownloadServeDelete(t *testing.T) {
	ctx := context.Background()
	s, _, v := newService(t, []byte("module"))
	if err := s.StartDownload(ctx, "p", nil); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("unapproved download: %v", err)
	}
	if err := s.StartDownload(ctx, "p", []string{"models.example.com"}); err != nil {
		t.Fatal(err)
	}
	if st := wait(t, s.Downloads, v); st.State != "ready" {
		t.Fatalf("status %+v", st)
	}
	f, _, err := s.Asset(ctx, "p", "m.bin")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := s.Asset(ctx, "p", "../x"); err == nil {
		t.Fatal("traversal accepted")
	}
	if _, _, err := s.Asset(ctx, "zzz", "m.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown plugin: %v", err)
	}
	if err := s.DeleteFiles(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Asset(ctx, "p", "m.bin"); err == nil {
		t.Fatal("file still served after delete")
	}
	info, _ := s.Overview(ctx, Prefs{})
	if len(info) != 2 || !info[0].ModuleOK {
		t.Fatalf("overview %+v", info)
	}
}

// TestPrefsKeepVoiceIDCase checks that an online voice id with capital letters,
// as services hand them out, passes the shape check.
func TestPrefsKeepVoiceIDCase(t *testing.T) {
	p := Prefs{TTSPlugin: "p", TTSVoice: "cgSgspJ2msm6clMCkdW9", Speed: 1}
	if err := p.Validate(); err != nil {
		t.Fatalf("mixed-case voice id rejected: %v", err)
	}
}

// multiEngineStore is a PluginSource with one multi-engine TTS plugin whose
// first engine offers only the voice "v1", and one enabled instance that has
// chosen that engine.
type multiEngineStore struct{ fakeStore }

func (s multiEngineStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) {
	return []plugins.Instance{{ID: "i", Enabled: true, Settings: map[string]any{"engine": "e1"}}}, nil
}

func (s multiEngineStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "p" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return plugins.Plugin{ID: "p", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: &pluginmeta.Voice{
		Kind: "tts", Runtime: "browser", EngineSetting: "engine",
		Engines: []pluginmeta.VoiceEngine{
			{ID: "e1", Voices: []pluginmeta.VoiceChoice{{ID: "v1", Label: "One"}}},
			{ID: "e2", Voices: []pluginmeta.VoiceChoice{{ID: "v2", Label: "Two"}}},
		},
	}}}, nil
}

// TestNormalizedPrefsDropsStaleVoice checks that a saved voice the resolved
// engine does not offer is dropped at read time, so an engine changed outside
// the voice page never leaves prefs pointing at a voice the module cannot use.
func TestNormalizedPrefsDropsStaleVoice(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Service{Client: NewClient(&fakeEngine{}, multiEngineStore{}), Prefs: NewPrefsStore(db)}

	// The instance chose engine e1, which offers only "v1": a saved "v2" is
	// stale and must be dropped.
	p, err := s.NormalizedPrefs(ctx, Prefs{TTSPlugin: "p", TTSVoice: "v2", Speed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p.TTSVoice != "" {
		t.Fatalf("stale voice kept: %+v", p)
	}
	// A voice the resolved engine offers is kept.
	p, err = s.NormalizedPrefs(ctx, Prefs{TTSPlugin: "p", TTSVoice: "v1", Speed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p.TTSVoice != "v1" {
		t.Fatalf("valid voice dropped: %+v", p)
	}
}
