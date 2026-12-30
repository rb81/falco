// This file is the voice adapter's plugin side. It finds voice plugins by the
// adapter named in their metadata (never by id) and asks them, through the
// plugin runtime, to prepare text for speaking. The heavy work (speech and
// recognition models) runs in the browser; the server-side plugin code only
// does text preparation, and the core's default chunker covers a plugin that
// has none or fails. Plugins reach the core only through this adapter.
package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/pluginrt"
	"falco/internal/plugins"
)

// Adapter is the name voice plugins give in their metadata.
const Adapter = "voice"

// prepareTimeout bounds one text-preparation call.
const prepareTimeout = 2 * time.Second

// PluginSource is the part of the plugin store the adapter needs.
type PluginSource interface {
	Latest(ctx context.Context, id string) (plugins.Plugin, error)
	ListPlugins(ctx context.Context, adapter string) ([]plugins.Plugin, error)
	InstancesOf(ctx context.Context, pluginID string) ([]plugins.Instance, error)
	RuntimeConfig(ctx context.Context, instanceID string) (pluginrt.Call, map[string]any, error)
	UpdateSettings(ctx context.Context, instanceID string, settings map[string]any, clearSecrets []string,
		approveHTTPInsecure, approvePrivateNet *bool) (plugins.Instance, error)
}

// ModuleSource supplies the browser module of a plugin by plugin id and
// engine id ("" for a flat plugin). The bytes are checked against the hash
// the plugin's metadata pins.
type ModuleSource interface {
	VoiceModule(pluginID, engineID string) ([]byte, bool)
}

// Client runs the voice adapter's operations.
type Client struct {
	engine  pluginrt.Engine
	plugins PluginSource
}

// NewClient creates an adapter client.
func NewClient(engine pluginrt.Engine, store PluginSource) *Client {
	return &Client{engine: engine, plugins: store}
}

// Plugins lists the installed voice plugins, newest version of each.
func (c *Client) Plugins(ctx context.Context) ([]plugins.Plugin, error) {
	list, err := c.plugins.ListPlugins(ctx, Adapter)
	if err != nil {
		return nil, err
	}
	out := list[:0]
	for _, p := range list {
		if p.Meta.Voice != nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// Plugin returns one installed voice plugin of the wanted kind ("tts" or
// "stt"; empty accepts either).
func (c *Client) Plugin(ctx context.Context, id, kind string) (plugins.Plugin, error) {
	p, err := c.plugins.Latest(ctx, id)
	if err != nil {
		return plugins.Plugin{}, err
	}
	if p.Adapter != Adapter || p.Meta.Voice == nil || (kind != "" && p.Meta.Voice.Kind != kind) {
		return plugins.Plugin{}, fmt.Errorf("voice: %q is not a %s voice plugin", id, kind)
	}
	return p, nil
}

// InstancesOf returns the instances of one plugin, for the engine choice
// that lives in an instance setting.
func (c *Client) InstancesOf(ctx context.Context, pluginID string) ([]plugins.Instance, error) {
	return c.plugins.InstancesOf(ctx, pluginID)
}

// SaveInstanceSettings writes one instance's settings through the store's
// schema-checked path.
func (c *Client) SaveInstanceSettings(ctx context.Context, instanceID string, settings map[string]any) (plugins.Instance, error) {
	return c.plugins.UpdateSettings(ctx, instanceID, settings, nil, nil, nil)
}

// Prepare turns text into speakable sentence chunks. A plugin that declares
// "prepare" is asked first; its answer is validated (count, length, UTF-8) and
// anything wrong falls back to the core default. The second result names who
// produced the chunks: "plugin" or "default".
func (c *Client) Prepare(ctx context.Context, pluginID, text string) ([]string, string) {
	text = Truncate(keepLines(text), 4096)
	if chunks, ok := c.fromPlugin(ctx, pluginID, text); ok {
		return chunks, "plugin"
	}
	return Chunk(Speakable(text), MaxChunkRunes), "default"
}

// keepLines keeps line breaks (so paragraph ends stay sentence ends) while
// dropping invalid UTF-8 and control characters.
func keepLines(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r >= ' ' && r != 0x7f {
			return r
		}
		return -1
	}, s)
}

// fromPlugin runs the plugin's prepare operation on its first enabled
// instance. It reports false when the plugin offers none or the answer is
// unusable. For remote-runtime plugins the same consent and key readiness
// that Speak and ListVoices enforce is required first: a remote plugin must
// not receive spoken text through prepare after the user withdrew consent.
func (c *Client) fromPlugin(ctx context.Context, pluginID, text string) ([]string, bool) {
	if pluginID == "" {
		return nil, false
	}
	p, err := c.plugins.Latest(ctx, pluginID)
	if err != nil || p.Adapter != Adapter || p.Meta.Voice == nil {
		return nil, false
	}
	engineID, err := c.SelectedEngine(ctx, p)
	if err != nil {
		return nil, false
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok || !m.Prepare {
		return nil, false
	}
	// Remote plugins gate every operation that hands text to the plugin on
	// the user's consent and stored key, exactly like Speak and ListVoices.
	if p.Meta.Voice.Runtime == "remote" {
		st, err := c.remoteInstance(ctx, p)
		if err != nil || !st.ready {
			return nil, false
		}
	}
	list, err := c.plugins.InstancesOf(ctx, pluginID)
	if err != nil {
		return nil, false
	}
	for _, inst := range list {
		if !inst.Enabled {
			continue
		}
		out, err := c.invoke(ctx, inst.ID, text)
		if err != nil {
			return nil, false
		}
		return validateChunks(out)
	}
	return nil, false
}

// invoke runs the prepare operation once with a short timeout.
func (c *Client) invoke(ctx context.Context, instanceID, text string) ([]byte, error) {
	call, settings, err := c.plugins.RuntimeConfig(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	call.Operation = "prepare"
	call.Request = map[string]any{"text": text, "max_chunk_runes": MaxChunkRunes, "settings": settings}
	call.Limits = pluginrt.Limits{Timeout: prepareTimeout}
	call.State = pluginrt.NewMemoryStateStore()
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return nil, err
	}
	return resp.Output, nil
}

// validateChunks accepts {"chunks": [...]} with a bounded number of
// non-empty, valid, bounded strings. The adapter never trusts the plugin.
func validateChunks(raw []byte) ([]string, bool) {
	var out struct {
		Chunks []string `json:"chunks"`
	}
	if len(raw) > 64<<10 || json.Unmarshal(raw, &out) != nil || len(out.Chunks) == 0 || len(out.Chunks) > MaxChunks {
		return nil, false
	}
	chunks := make([]string, 0, len(out.Chunks))
	for _, ch := range out.Chunks {
		ch = strings.TrimSpace(ch)
		if ch == "" || !utf8.ValidString(ch) || utf8.RuneCountInString(ch) > MaxChunkRunes || strings.ContainsAny(ch, "\x00") {
			return nil, false
		}
		chunks = append(chunks, ch)
	}
	return chunks, true
}
