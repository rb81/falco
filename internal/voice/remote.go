// This file is the voice adapter's remote side: text-to-speech plugins that
// call an online service instead of running a model in the browser. It holds
// the three things the core guards for them: the user's consent and key
// (read from the plugin's instance, where the key is stored encrypted), the
// "speak" operation (only the short spoken text goes out; audio comes back
// piece by piece), and the settings the page may edit. The core never names a
// provider: what a plugin sends, which tags it understands and which settings
// it has are all declared in its metadata.
package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
)

// Limits for one speak call. A chunk is at most MaxChunkRunes characters, so
// these are generous: eight megabytes of 24 kHz audio is about three minutes.
const (
	speakTimeout    = 45 * time.Second
	maxSpeakBytes   = 8 << 20
	maxSpeakEvents  = 2048
	maxSpeakChars   = 1000
	maxErrorChars   = 600
	consentSetting  = "consent"
	maxSettingBytes = 256
)

// Errors a remote plugin can report. The message is safe to show the user.
var (
	// ErrNotReady means the plugin has no key, no consent or is disabled.
	ErrNotReady = errors.New("voice: the remote voice is not set up (add the key and agree to what is sent)")
	// ErrNotRemote means the plugin does not run remotely.
	ErrNotRemote = errors.New("voice: this plugin does not run remotely")
)

// SpeakError is a failure the remote plugin reported, cleaned for display.
type SpeakError struct {
	Code      string
	Message   string
	Retryable bool
}

// Error returns the cleaned message.
func (e *SpeakError) Error() string { return e.Message }

// RemoteField is one setting the page may edit. Values of secret settings are
// never returned; Configured says whether one is stored.
type RemoteField struct {
	Name       string   `json:"name"`
	Label      string   `json:"label"`
	Help       string   `json:"help"`
	Type       string   `json:"type"`
	Options    []string `json:"options"`
	Value      string   `json:"value"`
	Secret     bool     `json:"secret"`
	Configured bool     `json:"configured"`
}

// RemoteInfo is the settings page's view of a remote plugin.
type RemoteInfo struct {
	InstanceID string   `json:"instance_id"`
	Hosts      []string `json:"hosts"`
	Sends      string   `json:"sends"`
	NotSent    string   `json:"not_sent"`
	SampleRate int      `json:"sample_rate"`
	Tags       []string `json:"tags"`
	Consent    bool     `json:"consent"`
	// AccountVoices says the plugin can list the user's own voices.
	AccountVoices bool          `json:"account_voices"`
	Fields        []RemoteField `json:"fields"`
}

// remoteState is what the core knows about one remote plugin's instance.
type remoteState struct {
	inst  plugins.Instance
	ready bool
}

// remoteInstance finds the first enabled instance of a remote plugin and says
// whether it is ready: every required secret stored, and the user's consent
// given. Consent is a boolean setting named "consent", set only through
// SaveRemote.
func (c *Client) remoteInstance(ctx context.Context, p plugins.Plugin) (remoteState, error) {
	list, err := c.plugins.InstancesOf(ctx, p.ID)
	if err != nil {
		return remoteState{}, err
	}
	for _, inst := range list {
		if !inst.Enabled {
			continue
		}
		have := map[string]bool{}
		for _, n := range inst.ConfiguredSecrets {
			have[n] = true
		}
		ready := inst.Settings[consentSetting] == true
		for _, s := range p.Meta.Settings {
			if s.Type == "secret" && !have[s.Name] {
				ready = false
			}
		}
		return remoteState{inst: inst, ready: ready}, nil
	}
	return remoteState{}, ErrNotReady
}

// RemoteReady reports whether a remote plugin could speak right now.
func (c *Client) RemoteReady(ctx context.Context, p plugins.Plugin) bool {
	st, err := c.remoteInstance(ctx, p)
	return err == nil && st.ready
}

// RemoteInfo builds the page's view of a remote plugin, or nil for any other.
func (c *Client) RemoteInfo(ctx context.Context, p plugins.Plugin) *RemoteInfo {
	v := p.Meta.Voice
	if v == nil || v.Runtime != "remote" {
		return nil
	}
	info := &RemoteInfo{
		Hosts: v.RemoteHosts(&p.Meta), Sends: v.Disclosure.Sends, NotSent: v.Disclosure.NotSent,
		AccountVoices: v.AccountVoices, SampleRate: v.SampleRate, Tags: append([]string{}, v.Tags...), Fields: []RemoteField{},
	}
	if info.Hosts == nil {
		info.Hosts = []string{}
	}
	st, err := c.remoteInstance(ctx, p)
	if err != nil {
		return info
	}
	info.InstanceID = st.inst.ID
	info.Consent = st.inst.Settings[consentSetting] == true
	have := map[string]bool{}
	for _, n := range st.inst.ConfiguredSecrets {
		have[n] = true
	}
	for _, s := range p.Meta.Settings {
		if s.Name == consentSetting {
			continue
		}
		f := RemoteField{Name: s.Name, Label: s.Label, Help: s.Help, Type: s.Type, Options: append([]string{}, s.Options...),
			Secret: s.Type == "secret", Configured: have[s.Name]}
		if v, ok := st.inst.Settings[s.Name].(string); ok && !f.Secret {
			f.Value = v
		}
		info.Fields = append(info.Fields, f)
	}
	return info
}

// SaveRemote stores what the user entered for a remote plugin. values holds
// only the settings the user filled in; an empty value leaves a stored one as
// it is. clear names secrets to delete. consent records whether the user
// agreed to what the plugin sends. Settings the plugin does not declare are
// refused, so the page cannot write anything else.
func (c *Client) SaveRemote(ctx context.Context, p plugins.Plugin, values map[string]string, clear []string, consent bool) error {
	if p.Meta.Voice == nil || p.Meta.Voice.Runtime != "remote" {
		return ErrNotRemote
	}
	st, err := c.remoteInstance(ctx, p)
	if err != nil && !errors.Is(err, ErrNotReady) {
		return err
	}
	if st.inst.ID == "" {
		return fmt.Errorf("%w: no enabled instance", ErrNotReady)
	}
	declared := map[string]pluginmeta.Setting{}
	for _, s := range p.Meta.Settings {
		declared[s.Name] = s
	}
	next := map[string]any{}
	for k, v := range st.inst.Settings {
		next[k] = v
	}
	for k, v := range values {
		s, ok := declared[k]
		if !ok || k == consentSetting || len(v) > maxSettingBytes || !utf8.ValidString(v) {
			return fmt.Errorf("voice: unknown or invalid setting %q", k)
		}
		v = strings.TrimSpace(v)
		switch {
		case s.Type == "secret" && v != "":
			next[k] = v
		case s.Type == "secret":
		case v == "":
			delete(next, k)
		default:
			next[k] = v
		}
	}
	next[consentSetting] = consent
	_, err = c.plugins.UpdateSettings(ctx, st.inst.ID, next, clear, nil, nil)
	return err
}

// Speak makes audio for one short text with a remote plugin. Each piece of
// 16-bit mono little-endian audio is passed to onAudio as it arrives (a piece
// can end in the middle of a sample). Only text and the chosen voice and speed
// are sent to the plugin. The call fails with ErrNotReady unless the plugin's
// consent and key are in place.
func (c *Client) Speak(ctx context.Context, pluginID, voice string, speed float64, text string, onAudio func([]byte) error) error {
	p, err := c.Plugin(ctx, pluginID, "tts")
	if err != nil {
		return err
	}
	if p.Meta.Voice.Runtime != "remote" {
		return ErrNotRemote
	}
	text = strings.TrimSpace(keepLines(text))
	if text == "" || utf8.RuneCountInString(text) > maxSpeakChars {
		return errors.New("voice: the text is empty or too long")
	}
	st, err := c.remoteInstance(ctx, p)
	if err != nil {
		return err
	}
	if !st.ready {
		return ErrNotReady
	}
	call, settings, err := c.plugins.RuntimeConfig(ctx, st.inst.ID)
	if err != nil {
		return err
	}
	call.Operation = "speak"
	call.Request = map[string]any{"text": text, "voice": voice, "speed": speed, "settings": settings,
		"configured_secrets": st.inst.ConfiguredSecrets}
	call.Limits = SpeakLimits()
	call.State = pluginrt.NewMemoryStateStore()
	total := 0
	call.OnEmit = func(raw json.RawMessage) error {
		var ev struct {
			Type string `json:"type"`
			PCM  string `json:"pcm_b64"`
		}
		if json.Unmarshal(raw, &ev) != nil || ev.Type != "audio" {
			return errors.New("voice: unexpected event from the plugin")
		}
		pcm, err := base64.StdEncoding.DecodeString(ev.PCM)
		if err != nil || len(pcm) == 0 {
			return errors.New("voice: the plugin sent audio that is not valid")
		}
		if total += len(pcm); total > maxSpeakBytes {
			return errors.New("voice: the plugin sent too much audio")
		}
		return onAudio(pcm)
	}
	ctx, cancel := context.WithTimeout(ctx, speakTimeout)
	defer cancel()
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return fmt.Errorf("voice: the plugin failed: %w", scrub(err))
	}
	var out struct {
		Error *struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if len(resp.Output) > 64<<10 || json.Unmarshal(resp.Output, &out) != nil {
		return errors.New("voice: the plugin answered in an unexpected way")
	}
	if out.Error != nil {
		return &SpeakError{Code: cleanLine(out.Error.Code, 40), Message: cleanLine(out.Error.Message, maxErrorChars), Retryable: out.Error.Retryable}
	}
	if total == 0 {
		return &SpeakError{Code: "no_audio", Message: "the voice service sent no audio", Retryable: true}
	}
	return nil
}

// scrub keeps a plugin-runtime error short and free of control characters.
func scrub(err error) error { return errors.New(cleanLine(err.Error(), maxErrorChars)) }

// cleanLine removes control characters and cuts text to max characters.
func cleanLine(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return strings.TrimSpace(s)
}

// RemoteTags returns the expression tags of the chosen remote voice plugin,
// or nil when the plugin is not remote or not ready. They are used to tell
// the chat agent what the voice understands.
func (c *Client) RemoteTags(ctx context.Context, pluginID string) []string {
	if pluginID == "" {
		return nil
	}
	p, err := c.Plugin(ctx, pluginID, "tts")
	if err != nil || p.Meta.Voice.Runtime != "remote" || !c.RemoteReady(ctx, p) {
		return nil
	}
	return p.Meta.Voice.Tags
}

// SpeakLimits are the runtime ceilings for one speak call. Audio travels as
// base64 (a third larger than the audio), and the runtime rejects a total
// above 16 MiB, so the budget is the audio limit plus the base64 overhead and
// a little room for the JSON around it.
func SpeakLimits() pluginrt.Limits {
	return pluginrt.Limits{Timeout: speakTimeout, MaxStreamEvents: maxSpeakEvents,
		MaxStreamTotalBytes: maxSpeakBytes*4/3 + 1<<20, MaxStreamHTTPBytes: 48 << 20}
}

// maxListedVoices bounds how many voices a plugin may list at once.
const maxListedVoices = 100

// ListVoices asks a remote plugin for the voices of the user's account. Only
// the search word is sent besides the key. Every entry is checked: the id must
// have the plain shape of a voice id and the texts are cut and cleaned, so
// whatever the service sends cannot break the page.
func (c *Client) ListVoices(ctx context.Context, pluginID, search string) ([]pluginmeta.VoiceChoice, error) {
	p, err := c.Plugin(ctx, pluginID, "tts")
	if err != nil {
		return nil, err
	}
	if p.Meta.Voice.Runtime != "remote" || !p.Meta.Voice.AccountVoices {
		return nil, ErrNotRemote
	}
	st, err := c.remoteInstance(ctx, p)
	if err != nil {
		return nil, err
	}
	if !st.ready {
		return nil, ErrNotReady
	}
	call, settings, err := c.plugins.RuntimeConfig(ctx, st.inst.ID)
	if err != nil {
		return nil, err
	}
	call.Operation = "voices"
	call.Request = map[string]any{"search": cleanLine(search, 60), "settings": settings, "configured_secrets": st.inst.ConfiguredSecrets}
	call.Limits = pluginrt.Limits{Timeout: 20 * time.Second}
	call.State = pluginrt.NewMemoryStateStore()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return nil, fmt.Errorf("voice: the plugin failed: %w", scrub(err))
	}
	var out struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Voices []struct {
			ID       string `json:"id"`
			Label    string `json:"label"`
			Gender   string `json:"gender"`
			Language string `json:"language"`
		} `json:"voices"`
	}
	if len(resp.Output) > 512<<10 || json.Unmarshal(resp.Output, &out) != nil {
		return nil, errors.New("voice: the plugin answered in an unexpected way")
	}
	if out.Error != nil {
		return nil, &SpeakError{Code: cleanLine(out.Error.Code, 40), Message: cleanLine(out.Error.Message, maxErrorChars)}
	}
	list := []pluginmeta.VoiceChoice{}
	for _, v := range out.Voices {
		if !pluginmeta.ValidVoiceID(v.ID) || len(list) >= maxListedVoices {
			continue
		}
		label := cleanLine(v.Label, 100)
		if label == "" {
			label = v.ID
		}
		list = append(list, pluginmeta.VoiceChoice{ID: v.ID, Label: label, Gender: cleanLine(v.Gender, 20), Language: cleanLine(v.Language, 20)})
	}
	return list, nil
}
