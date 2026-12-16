// This file tests the adapter's text preparation: plugin output is validated
// and the core default covers a missing, failing or misbehaving plugin.
package voice

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
)

// fakeEngine answers every call with a fixed output or error.
type fakeEngine struct {
	out string
	err error
	op  string
}

// Call records the operation and returns the canned answer.
func (f *fakeEngine) Call(_ context.Context, c pluginrt.Call) (pluginrt.Response, error) {
	f.op = c.Operation
	return pluginrt.Response{Output: json.RawMessage(f.out)}, f.err
}

// Close does nothing.
func (f *fakeEngine) Close(context.Context) error { return nil }

// fakeStore holds one voice plugin with one instance.
type fakeStore struct{ prepare bool }

// Latest returns the plugin.
func (s fakeStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "p" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return plugins.Plugin{ID: "p", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: &pluginmeta.Voice{Kind: "tts", Prepare: s.prepare}}}, nil
}

// ListPlugins returns the plugin.
func (s fakeStore) ListPlugins(ctx context.Context, _ string) ([]plugins.Plugin, error) {
	p, _ := s.Latest(ctx, "p")
	return []plugins.Plugin{p}, nil
}

// InstancesOf returns one enabled instance.
func (s fakeStore) InstancesOf(context.Context, string) ([]plugins.Instance, error) {
	return []plugins.Instance{{ID: "i", Enabled: true}}, nil
}

// RuntimeConfig returns an empty call.
func (s fakeStore) RuntimeConfig(context.Context, string) (pluginrt.Call, map[string]any, error) {
	return pluginrt.Call{}, map[string]any{}, nil
}

// UpdateSettings is not used by these tests.
func (s fakeStore) UpdateSettings(context.Context, string, map[string]any, []string, *bool, *bool) (plugins.Instance, error) {
	return plugins.Instance{}, nil
}

// TestPrepare checks the plugin path, validation and the default fallback.
func TestPrepare(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("a", MaxChunkRunes+1)
	cases := []struct {
		name   string
		store  fakeStore
		engine *fakeEngine
		who    string
		want   int
		wantOp string
	}{
		{"plugin answer", fakeStore{true}, &fakeEngine{out: `{"chunks":["One.","Two."]}`}, "plugin", 2, "prepare"},
		{"no prepare declared", fakeStore{false}, &fakeEngine{out: `{"chunks":["One."]}`}, "default", 2, ""},
		{"plugin fails", fakeStore{true}, &fakeEngine{err: errors.New("boom")}, "default", 2, "prepare"},
		{"bad json", fakeStore{true}, &fakeEngine{out: `nope`}, "default", 2, "prepare"},
		{"empty chunk", fakeStore{true}, &fakeEngine{out: `{"chunks":["ok",""]}`}, "default", 2, "prepare"},
		{"chunk too long", fakeStore{true}, &fakeEngine{out: `{"chunks":["` + long + `"]}`}, "default", 2, "prepare"},
		{"too many", fakeStore{true}, &fakeEngine{out: `{"chunks":["a","a","a","a","a","a","a","a","a","a","a","a","a"]}`}, "default", 2, "prepare"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			chunks, who := NewClient(c.engine, c.store).Prepare(ctx, "p", "Hello **there**. See https://x.example/y now.")
			if who != c.who || len(chunks) != c.want || c.engine.op != c.wantOp {
				t.Fatalf("got %q %q op=%q", who, chunks, c.engine.op)
			}
		})
	}
	if _, who := NewClient(&fakeEngine{}, fakeStore{true}).Prepare(ctx, "unknown", "Hi."); who != "default" {
		t.Fatal("unknown plugin must use the default")
	}
	if _, err := NewClient(&fakeEngine{}, fakeStore{true}).Plugin(ctx, "p", "stt"); err == nil {
		t.Fatal("a tts plugin must not pass as stt")
	}
}
