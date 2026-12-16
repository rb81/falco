// This file tests the remote voice side: readiness (key and consent), the
// speak call (events checked and bounded, errors cleaned), saving settings
// (only declared ones, merged with what is stored) and the tag instruction.
package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
)

// remoteStore holds one remote tts plugin "r" with one instance.
type remoteStore struct {
	inst    plugins.Instance
	saved   map[string]any
	cleared []string
}

func remotePlugin() plugins.Plugin {
	return plugins.Plugin{ID: "r", Adapter: Adapter, Meta: pluginmeta.Metadata{
		Settings: []pluginmeta.Setting{{Name: "api_key", Type: "secret"}, {Name: "model", Type: "enum", Options: []string{"a", "b"}}, {Name: "consent", Type: "boolean"}},
		Voice: &pluginmeta.Voice{Kind: "tts", Runtime: "remote", SampleRate: 24000, Tags: []string{"[laughs]"},
			Voices:     []pluginmeta.VoiceChoice{{ID: "v", Label: "V"}},
			Disclosure: pluginmeta.VoiceDisclosure{Sends: "text", NotSent: "all else"}}}}
}

func (s *remoteStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "r" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return remotePlugin(), nil
}
func (s *remoteStore) ListPlugins(context.Context, string) ([]plugins.Plugin, error) {
	return []plugins.Plugin{remotePlugin()}, nil
}
func (s *remoteStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) {
	return []plugins.Instance{s.inst}, nil
}
func (s *remoteStore) RuntimeConfig(context.Context, string) (pluginrt.Call, map[string]any, error) {
	return pluginrt.Call{}, s.inst.Settings, nil
}
func (s *remoteStore) UpdateSettings(_ context.Context, _ string, settings map[string]any, clear []string, _, _ *bool) (plugins.Instance, error) {
	s.saved, s.cleared = settings, clear
	return s.inst, nil
}

// emitEngine emits canned events, then answers with output.
type emitEngine struct {
	events []string
	out    string
}

func (e emitEngine) Call(_ context.Context, c pluginrt.Call) (pluginrt.Response, error) {
	for _, ev := range e.events {
		if err := c.OnEmit(json.RawMessage(ev)); err != nil {
			return pluginrt.Response{}, err
		}
	}
	return pluginrt.Response{Output: json.RawMessage(e.out)}, nil
}
func (emitEngine) Close(context.Context) error { return nil }

// audioEvent builds an audio event of n bytes.
func audioEvent(n int) string {
	return `{"type":"audio","pcm_b64":"` + base64.StdEncoding.EncodeToString(make([]byte, n)) + `"}`
}

func readyStore() *remoteStore {
	return &remoteStore{inst: plugins.Instance{ID: "i", Enabled: true, ConfiguredSecrets: []string{"api_key"},
		Settings: map[string]any{"consent": true, "model": "a"}}}
}

// TestRemoteReadiness checks that the plugin speaks only with key and consent.
func TestRemoteReadiness(t *testing.T) {
	ctx := context.Background()
	for name, mod := range map[string]func(*remoteStore){
		"no key":     func(s *remoteStore) { s.inst.ConfiguredSecrets = nil },
		"no consent": func(s *remoteStore) { s.inst.Settings["consent"] = false },
		"disabled":   func(s *remoteStore) { s.inst.Enabled = false },
	} {
		st := readyStore()
		mod(st)
		c := NewClient(emitEngine{events: []string{audioEvent(4)}, out: `{}`}, st)
		err := c.Speak(ctx, "r", "v", 1, "Hi.", func([]byte) error { return nil })
		if !errors.Is(err, ErrNotReady) {
			t.Errorf("%s: got %v, want ErrNotReady", name, err)
		}
		if c.RemoteTags(ctx, "r") != nil {
			t.Errorf("%s: tags offered for a voice that cannot speak", name)
		}
	}
	if tags := NewClient(nil, readyStore()).RemoteTags(ctx, "r"); len(tags) != 1 {
		t.Fatalf("tags: %v", tags)
	}
}

// TestRemoteSpeak checks audio hand-over, bounds and error mapping.
func TestRemoteSpeak(t *testing.T) {
	ctx := context.Background()
	var got int
	sink := func(b []byte) error { got += len(b); return nil }
	if err := NewClient(emitEngine{events: []string{audioEvent(5), audioEvent(7)}, out: `{"rate":24000}`}, readyStore()).Speak(ctx, "r", "v", 1, "Hi.", sink); err != nil || got != 12 {
		t.Fatalf("speak: %v %d", err, got)
	}
	cases := map[string]emitEngine{
		"wrong event":  {events: []string{`{"type":"text"}`}, out: `{}`},
		"bad base64":   {events: []string{`{"type":"audio","pcm_b64":"@@@"}`}, out: `{}`},
		"too much":     {events: []string{audioEvent(maxSpeakBytes), audioEvent(1)}, out: `{}`},
		"no audio":     {out: `{}`},
		"bad output":   {events: []string{audioEvent(4)}, out: `nope`},
		"plugin error": {out: `{"error":{"code":"rate_limited\n","message":"slow\u0000 down","retryable":true}}`},
	}
	for name, e := range cases {
		if err := NewClient(e, readyStore()).Speak(ctx, "r", "v", 1, "Hi.", sink); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	err := NewClient(cases["plugin error"], readyStore()).Speak(ctx, "r", "v", 1, "Hi.", sink)
	var se *SpeakError
	if !errors.As(err, &se) || se.Code != "rate_limited" || strings.ContainsAny(se.Message, "\x00\n") || !se.Retryable {
		t.Fatalf("error not cleaned: %#v", err)
	}
	if NewClient(emitEngine{}, readyStore()).Speak(ctx, "r", "v", 1, "  ", sink) == nil {
		t.Fatal("empty text must be refused")
	}
	if NewClient(emitEngine{}, readyStore()).Speak(ctx, "r", "v", 1, strings.Repeat("a", maxSpeakChars+1), sink) == nil {
		t.Fatal("long text must be refused")
	}
}

// TestSaveRemote checks that only declared settings are written, merged with
// the stored ones, and that consent is always written.
func TestSaveRemote(t *testing.T) {
	ctx := context.Background()
	st := readyStore()
	c := NewClient(nil, st)
	p := remotePlugin()
	if err := c.SaveRemote(ctx, p, map[string]string{"api_key": " k ", "model": ""}, []string{"x"}, false); err != nil {
		t.Fatal(err)
	}
	if st.saved["api_key"] != "k" || st.saved["consent"] != false || st.cleared[0] != "x" {
		t.Fatalf("saved: %v", st.saved)
	}
	if _, has := st.saved["model"]; has {
		t.Fatal("an empty value must remove an optional setting")
	}
	for _, bad := range []map[string]string{{"other": "x"}, {"consent": "true"}} {
		if c.SaveRemote(ctx, p, bad, nil, true) == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
	if err := c.SaveRemote(ctx, plugins.Plugin{Meta: pluginmeta.Metadata{Voice: &pluginmeta.Voice{Kind: "tts", Runtime: "browser"}}}, nil, nil, true); !errors.Is(err, ErrNotRemote) {
		t.Fatalf("browser plugin: %v", err)
	}
	// An empty secret keeps the stored key: it is not written at all.
	if err := c.SaveRemote(ctx, p, map[string]string{"api_key": ""}, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, has := st.saved["api_key"]; has {
		t.Fatal("an empty key must not overwrite the stored one")
	}
}

// TestRemoteInfoHidesSecrets checks the page view never carries a secret value.
func TestRemoteInfoHidesSecrets(t *testing.T) {
	st := readyStore()
	st.inst.Settings["api_key"] = "sk-live-123"
	info := NewClient(nil, st).RemoteInfo(context.Background(), remotePlugin())
	raw, _ := json.Marshal(info)
	if strings.Contains(string(raw), "sk-live-123") || !info.Consent || len(info.Fields) != 2 || !info.Fields[0].Configured {
		t.Fatalf("info: %s", raw)
	}
}

// TestInstructionFor checks the tag instruction stays within its size bound.
func TestInstructionFor(t *testing.T) {
	if InstructionFor(nil) != Instruction {
		t.Fatal("no tags must give the plain instruction")
	}
	many := make([]string, 30)
	for i := range many {
		many[i] = "[abcdefghijklmnopqrstuvw]"
	}
	got := InstructionFor(many)
	if !strings.Contains(got, "[abcdefghijklmnopqrstuvw]") || len(got) > MaxInstructionBytes+400 {
		t.Fatalf("instruction size %d", len(got))
	}
}
