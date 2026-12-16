// This file tests, through the running app, that the bundled voice plugins are
// registered on a database that never had them and that the Voice settings API
// lists them with a working download route, and that an instance pinned to an
// older plugin version is reported as outdated everywhere the UI looks.
package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/storage"
)

// voiceState is the part of GET /api/voice these tests read.
type voiceState struct {
	Available bool `json:"available"`
	Plugins   []struct {
		ID      string                `json:"id"`
		Kind    string                `json:"kind"`
		Voices  []struct{ ID string } `json:"voices"`
		Sources []struct {
			Host    string `json:"host"`
			Licence string `json:"licence"`
		} `json:"sources"`
		ModuleOK bool `json:"module_ok"`
		Status   struct {
			State string `json:"state"`
			Total int64  `json:"total"`
			Error string `json:"error"`
		} `json:"status"`
	} `json:"plugins"`
}

// TestVoicePluginsRegisteredOnExistingDatabase removes the voice plugins from
// an existing database, restarts, and expects them back, listed and
// downloadable.
func TestVoicePluginsRegisteredOnExistingDatabase(t *testing.T) {
	dir := t.TempDir()
	s := startApp(t, dir)
	s.c.login(true)
	s.stop(t)

	db, err := storage.Open(context.Background(), filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DELETE FROM plugin_instances WHERE plugin_id IN (SELECT id FROM plugins WHERE adapter = 'voice')`, `INSERT INTO plugin_removal(plugin_id) SELECT DISTINCT id FROM plugins WHERE adapter = 'voice'`, `DELETE FROM plugins WHERE adapter = 'voice'`, `DELETE FROM plugin_removal`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s = startApp(t, dir)
	defer s.stop(t)
	c := s.c
	c.login(false)
	for _, id := range []string{"stt-whisper", "tts-kokoro", "stt-moonshine", "tts-heart", "tts-elevenlabs"} {
		c.must(http.StatusNoContent, "POST", "/api/plugins/"+id+"/install", nil)
	}
	var st voiceState
	decode(t, c.must(http.StatusOK, "GET", "/api/voice", nil), &st)
	kinds := map[string]bool{}
	for _, p := range st.Plugins {
		kinds[p.Kind] = true
		if p.Status.State == "setup" {
			// An online voice has nothing to download; it needs a key.
			if !p.ModuleOK || len(p.Voices) == 0 {
				t.Errorf("incomplete online voice: %+v", p)
			}
			continue
		}
		if !p.ModuleOK || p.Status.State != "none" || p.Status.Total == 0 || len(p.Sources) == 0 || p.Sources[0].Licence == "" || p.Sources[0].Host == "" {
			t.Errorf("incomplete listing: %+v", p)
		}
		if p.Kind == "tts" && len(p.Voices) == 0 {
			t.Errorf("%s lists no voices", p.ID)
		}
	}
	if !st.Available || !kinds["tts"] || !kinds["stt"] {
		t.Fatalf("voice plugins missing: %+v", st)
	}

	// The download needs the user's approval of the hosts, and a source the
	// user points at a local fake model server fails visibly, with a reason.
	id := st.Plugins[0].ID
	c.must(http.StatusConflict, "POST", "/api/voice/plugins/"+id+"/download", map[string]any{"approved_hosts": []string{}})
	c.must(http.StatusConflict, "POST", "/api/voice/plugins/"+id+"/cancel", nil)
	c.must(http.StatusNotFound, "POST", "/api/voice/plugins/no-such-plugin/cancel", nil)
	fake := httptest.NewTLSServer(http.NotFoundHandler())
	defer fake.Close()
	var cur map[string]any
	decode(t, c.must(http.StatusOK, "GET", "/api/voice", nil), &cur)
	prefs := cur["prefs"].(map[string]any)
	over := map[string]string{}
	var srcs []struct{ ID string }
	for _, p := range cur["plugins"].([]any) {
		if p.(map[string]any)["id"] == id {
			for _, x := range p.(map[string]any)["sources"].([]any) {
				srcs = append(srcs, struct{ ID string }{x.(map[string]any)["id"].(string)})
			}
		}
	}
	host := fake.Listener.Addr().String()
	for _, x := range srcs {
		over[x.ID] = "https://" + host + "/" + x.ID + "/"
	}
	prefs["overrides"] = over
	c.must(http.StatusOK, "PUT", "/api/voice", prefs)
	c.must(http.StatusAccepted, "POST", "/api/voice/plugins/"+id+"/download", map[string]any{"approved_hosts": []string{host}})
	deadline := time.Now().Add(10 * time.Second)
	for {
		decode(t, c.must(http.StatusOK, "GET", "/api/voice", nil), &st)
		if s := st.Plugins[0]; s.ID == id && s.Status.State == "error" {
			if s.Status.Error == "" {
				t.Fatal("failed download has no reason")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("download never failed: %+v", st.Plugins)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestOutdatedInstanceIsReported pins a provider to an older plugin version and
// expects it in the instance view, /api/updates and the plugin list.
func TestOutdatedInstanceIsReported(t *testing.T) {
	sc, provider := newScript(t)
	defer sc.free()
	dir := t.TempDir()
	s := startApp(t, dir)
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)

	db, err := storage.Open(context.Background(), filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		 SELECT id, '0.1.0', adapter, digest, source, metadata_json, built_in, '2000-01-01T00:00:00Z' FROM plugins WHERE id = 'openai-compatible' AND version <> '0.1.0' LIMIT 1`,
		`UPDATE plugin_instances SET plugin_version = '0.1.0' WHERE id = 'p1'`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var up struct {
		Updates []struct {
			ID     string `json:"id"`
			Update struct {
				Version, Current string
			} `json:"update"`
		} `json:"updates"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/updates", nil), &up)
	if len(up.Updates) != 1 || up.Updates[0].ID != "p1" || up.Updates[0].Update.Current != "0.1.0" || up.Updates[0].Update.Version == "" {
		t.Fatalf("updates: %+v", up)
	}
	var plugins struct {
		Plugins []struct {
			ID       string `json:"id"`
			Outdated int    `json:"outdated"`
		} `json:"plugins"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/plugins", nil), &plugins)
	found := false
	for _, p := range plugins.Plugins {
		if p.ID == "openai-compatible" {
			found = p.Outdated == 1
		}
	}
	if !found {
		t.Fatalf("plugin list does not flag the outdated account: %+v", plugins)
	}
	c.must(http.StatusOK, "POST", "/api/instances/p1/upgrade", nil)
	decode(t, c.must(http.StatusOK, "GET", "/api/updates", nil), &up)
	if len(up.Updates) != 0 {
		t.Fatalf("still outdated after the update: %+v", up)
	}
}

// TestUninstallClearsVoiceChoice checks removing the chosen speech plugin
// empties the saved choice instead of leaving it pointing at nothing.
func TestUninstallClearsVoiceChoice(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	c.must(http.StatusNoContent, "POST", "/api/plugins/stt-moonshine/install", nil)
	c.must(http.StatusOK, "PUT", "/api/voice", map[string]any{"stt_plugin": "stt-moonshine", "tts_plugin": "", "tts_voice": "", "speed": 1.0, "overrides": map[string]string{}})
	c.must(http.StatusNoContent, "DELETE", "/api/plugins/stt-moonshine", nil)
	var cur struct {
		Prefs struct {
			STT string `json:"stt_plugin"`
		} `json:"prefs"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/voice", nil), &cur)
	if cur.Prefs.STT != "" {
		t.Fatalf("choice kept: %q", cur.Prefs.STT)
	}
}

// TestRecommendedRecognitionIsDefault checks that with nothing saved the
// plugin that declares itself recommended is the chosen speech recognition,
// and that a saved choice always wins.
func TestRecommendedRecognitionIsDefault(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	chosen := func() string {
		var cur struct {
			Prefs struct {
				STT string `json:"stt_plugin"`
			} `json:"prefs"`
		}
		decode(t, c.must(http.StatusOK, "GET", "/api/voice", nil), &cur)
		return cur.Prefs.STT
	}
	c.must(http.StatusNoContent, "POST", "/api/plugins/stt-whisper/install", nil)
	if got := chosen(); got != "" {
		t.Fatalf("default without the recommended plugin installed: %q", got)
	}
	c.must(http.StatusNoContent, "POST", "/api/plugins/stt-moonshine/install", nil)
	if got := chosen(); got != "stt-moonshine" {
		t.Fatalf("default: %q", got)
	}
	c.must(http.StatusOK, "PUT", "/api/voice", map[string]any{"stt_plugin": "stt-whisper", "tts_plugin": "", "tts_voice": "", "speed": 1.0, "overrides": map[string]string{}})
	if got := chosen(); got != "stt-whisper" {
		t.Fatalf("saved choice replaced: %q", got)
	}
}

// TestReplyDepthSaved checks the reply depth is saved, defaults to deep and
// refuses unknown values.
func TestReplyDepthSaved(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	depth := func() string {
		var cur struct {
			Prefs struct {
				Depth string `json:"reply_depth"`
			} `json:"prefs"`
		}
		decode(t, c.must(http.StatusOK, "GET", "/api/voice", nil), &cur)
		return cur.Prefs.Depth
	}
	put := func(want int, d string) {
		c.must(want, "PUT", "/api/voice", map[string]any{"stt_plugin": "", "tts_plugin": "", "tts_voice": "", "speed": 1.0, "overrides": map[string]string{}, "reply_depth": d})
	}
	if got := depth(); got != "deep" {
		t.Fatalf("default: %q", got)
	}
	put(http.StatusOK, "fast")
	if got := depth(); got != "fast" {
		t.Fatalf("saved: %q", got)
	}
	put(http.StatusBadRequest, "instant")
	put(http.StatusOK, "")
	if got := depth(); got != "deep" {
		t.Fatalf("empty means deep: %q", got)
	}
}
