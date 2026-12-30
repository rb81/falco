// Package voice is Falco's voice adapter. It groups the parts the application
// and web layer use: the adapter client, the model cache, the downloader, the preferences and the
// per-conversation modes. It also builds the settings page's view of the
// installed voice plugins and checks plugin modules before they are served.
package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// ErrModule means a plugin's browser module is missing or does not match the
// hash its metadata pins; it is then never served.
var ErrModule = errors.New("voice: the plugin module is missing or does not match its pinned hash")

// Service is everything the voice feature needs at run time.
type Service struct {
	Client    *Client
	Files     *Files
	Downloads *Downloader
	Prefs     *PrefsStore
	Modules   ModuleSource
	Modes     *Modes
}

// Module returns a plugin's browser module for the selected engine after
// checking it against the hash its metadata pins. Flat plugins have one
// module; a multi-engine plugin serves the module of the engine its first
// enabled instance selects.
func (s *Service) Module(ctx context.Context, pluginID string) ([]byte, error) {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return nil, ErrNotFound
	}
	engineID, err := s.Client.SelectedEngine(ctx, p)
	if err != nil {
		return nil, err
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok {
		return nil, ErrNotFound
	}
	b, ok := s.Modules.VoiceModule(pluginID, m.Engine)
	sum := sha256.Sum256(b)
	if !ok || int64(len(b)) != m.Module.Size || hex.EncodeToString(sum[:]) != m.Module.SHA256 {
		return nil, ErrModule
	}
	return b, nil
}

// EngineModule returns one named engine's browser module, checked against
// that engine's own pin (not the selected engine's). The frame page uses the
// engine-explicit module URL so the page and the module always agree on the
// engine, even if the setting changes between the two requests.
func (s *Service) EngineModule(ctx context.Context, pluginID, engineID string) ([]byte, error) {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return nil, ErrNotFound
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok || m.Engine == "" {
		return nil, ErrNotFound
	}
	b, ok := s.Modules.VoiceModule(pluginID, m.Engine)
	sum := sha256.Sum256(b)
	if !ok || int64(len(b)) != m.Module.Size || hex.EncodeToString(sum[:]) != m.Module.SHA256 {
		return nil, ErrModule
	}
	return b, nil
}

// PluginInfo is the settings page's view of one voice plugin.
type PluginInfo struct {
	ID           string                       `json:"id"`
	Name         string                       `json:"name"`
	Purpose      string                       `json:"purpose"`
	Kind         string                       `json:"kind"`
	Runtime      string                       `json:"runtime"`
	Version      string                       `json:"version"`
	Voices       []pluginmeta.VoiceChoice     `json:"voices"`
	Requirements pluginmeta.VoiceRequirements `json:"requirements"`
	Sources      []SourceInfo                 `json:"sources"`
	ModuleOK     bool                         `json:"module_ok"`
	Status       Status                       `json:"status"`
	// Remote is set for a plugin that calls an online service.
	Remote *RemoteInfo `json:"remote"`
	// Engines lists the models of a multi-engine plugin, each with its own
	// download state. Flat plugins leave it nil; the top-level fields then
	// describe the selected engine, so older pages keep working. When no
	// engine is saved (Engine is empty), the top-level status fields stay at
	// their zero values on purpose: there is no selected engine to describe,
	// and voice work refuses until one is picked. Readers must check Engine
	// (or use Engines) rather than render the zero Status as a download state.
	Engines []EngineInfo `json:"engines,omitempty"`
	// Engine is the selected engine's id of a multi-engine plugin, so the
	// settings page can preselect it. Flat plugins leave it empty.
	Engine string `json:"engine,omitempty"`
}

// EngineInfo is the settings page's view of one engine of a multi-engine
// plugin.
type EngineInfo struct {
	ID           string                       `json:"id"`
	Label        string                       `json:"label"`
	Detail       string                       `json:"detail"`
	Version      string                       `json:"version"`
	Voices       []pluginmeta.VoiceChoice     `json:"voices"`
	Requirements pluginmeta.VoiceRequirements `json:"requirements"`
	Sources      []SourceInfo                 `json:"sources"`
	ModuleOK     bool                         `json:"module_ok"`
	Status       Status                       `json:"status"`
}

// SourceInfo describes one place files come from, for the user's approval.
type SourceInfo struct {
	ID            string   `json:"id"`
	BaseURL       string   `json:"base_url"`
	Override      string   `json:"override"`
	Host          string   `json:"host"`
	Licence       string   `json:"licence"`
	Version       string   `json:"version"`
	RedirectHosts []string `json:"redirect_hosts"`
}

// Overview lists every installed voice plugin with its download state.
func (s *Service) Overview(ctx context.Context, prefs Prefs) ([]PluginInfo, error) {
	list, err := s.Client.Plugins(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PluginInfo, 0, len(list))
	for _, p := range list {
		out = append(out, s.info(ctx, p, prefs))
	}
	return out, nil
}

// WithDefaults fills the speech recognition choice when none is saved: the
// installed plugin that declares itself recommended is used. The default is
// offered only before the first save — a saved choice, including "no
// recognition", is never replaced. Only the recognition plugin is defaulted,
// because voice mode cannot start without one.
func (s *Service) WithDefaults(ctx context.Context, prefs Prefs) Prefs {
	if prefs.STTPlugin != "" {
		return prefs
	}
	saved, err := s.Prefs.Saved(ctx)
	if err != nil || saved {
		return prefs
	}
	list, err := s.Client.Plugins(ctx)
	if err != nil {
		return prefs
	}
	for _, p := range list {
		if v := p.Meta.Voice; v != nil && v.Kind == "stt" && v.Recommended {
			prefs.STTPlugin = p.ID
			break
		}
	}
	return prefs
}

// info builds the view of one plugin. Flat plugins fill the top-level fields
// as before; multi-engine plugins list every engine in Engines and repeat the
// selected engine's view in the top-level fields, so older pages keep working.
func (s *Service) info(ctx context.Context, p plugins.Plugin, prefs Prefs) PluginInfo {
	v := p.Meta.Voice
	if v.Runtime == "remote" {
		return s.remoteInfo(ctx, p)
	}
	out := PluginInfo{ID: p.ID, Name: p.Meta.Name, Purpose: p.Meta.Purpose, Kind: v.Kind, Runtime: v.Runtime}
	if len(v.Engines) == 0 {
		m, _ := ModelFor(v, "")
		out.Version = m.Version
		out.Voices = m.Voices
		out.Requirements = m.Requirements
		out.Sources = s.sourceInfos(p.ID, m, prefs)
		_, modErr := s.Module(ctx, p.ID)
		out.ModuleOK = modErr == nil
		out.Status = s.Downloads.Status(p.ID, m)
		if out.Voices == nil {
			out.Voices = []pluginmeta.VoiceChoice{}
		}
		return out
	}
	selected, err := s.Client.SelectedEngine(ctx, p)
	if err != nil {
		selected = ""
	}
	out.Engine = selected
	for _, e := range v.Engines {
		m, _ := ModelFor(v, e.ID)
		ei := EngineInfo{
			ID: e.ID, Label: e.Label, Detail: e.Detail, Version: e.Version,
			Voices: e.Voices, Requirements: e.Requirements,
			Sources: s.sourceInfos(p.ID, m, prefs),
			Status:  s.Downloads.Status(p.ID, m),
		}
		if ei.Voices == nil {
			ei.Voices = []pluginmeta.VoiceChoice{}
		}
		b, ok := s.Modules.VoiceModule(p.ID, e.ID)
		sum := sha256.Sum256(b)
		ei.ModuleOK = ok && int64(len(b)) == e.Module.Size && hex.EncodeToString(sum[:]) == e.Module.SHA256
		out.Engines = append(out.Engines, ei)
		if e.ID == selected {
			out.Version, out.Voices, out.Requirements = e.Version, ei.Voices, e.Requirements
			out.Sources, out.ModuleOK, out.Status = ei.Sources, ei.ModuleOK, ei.Status
		}
	}
	return out
}

// sourceInfos builds the settings view of one model's sources, applying the
// user's overrides, which are keyed by the source's full name.
func (s *Service) sourceInfos(pluginID string, m Model, prefs Prefs) []SourceInfo {
	srcs := make([]SourceInfo, 0, len(m.Sources))
	for _, src := range m.Sources {
		o := prefs.Overrides[OverrideKey(pluginID, m, src.ID)]
		raw, redirects := src.BaseURL, src.RedirectHosts
		if o != "" {
			raw, redirects = o, nil
		}
		if redirects == nil {
			redirects = []string{}
		}
		host := ""
		if u, err := ParseBase(raw); err == nil {
			host = u.Host
		}
		srcs = append(srcs, SourceInfo{ID: src.ID, BaseURL: src.BaseURL, Override: o, Host: host,
			Licence: src.Licence, Version: src.Version, RedirectHosts: redirects})
	}
	return srcs
}

// remoteInfo builds the view of a remote plugin. It has no files, so the state
// is "ready" once the key is stored and the user has agreed to what is sent,
// and "setup" until then.
func (s *Service) remoteInfo(ctx context.Context, p plugins.Plugin) PluginInfo {
	v := p.Meta.Voice
	voices := v.Voices
	if voices == nil {
		voices = []pluginmeta.VoiceChoice{}
	}
	st := Status{State: "setup"}
	if s.Client.RemoteReady(ctx, p) {
		st.State = "ready"
	}
	return PluginInfo{
		ID: p.ID, Name: p.Meta.Name, Purpose: p.Meta.Purpose, Kind: v.Kind, Runtime: v.Runtime, Version: v.Version,
		Voices: voices, Sources: []SourceInfo{}, ModuleOK: true, Status: st, Remote: s.Client.RemoteInfo(ctx, p),
	}
}

// SaveRemote stores the key, settings and consent of a remote plugin. When
// consent is withdrawn, the plugin is cleared from the voice preferences so
// the page never shows a remote voice as selected after the user revoked the
// agreement.
func (s *Service) SaveRemote(ctx context.Context, pluginID string, values map[string]string, clear []string, consent bool) error {
	p, err := s.Client.Plugin(ctx, pluginID, "tts")
	if err != nil {
		return ErrNotFound
	}
	if err := s.Client.SaveRemote(ctx, p, values, clear, consent); err != nil {
		return err
	}
	if !consent && s.Prefs != nil {
		return s.Prefs.ClearPlugin(ctx, pluginID)
	}
	return nil
}

// ErrBadPrefs means the chosen plugins or voice are not installed or do not
// fit their role.
var ErrBadPrefs = errors.New("voice: the chosen plugin or voice is not available")

// SavePrefs checks that the chosen plugins exist with the right kind and that
// the voice belongs to the TTS plugin, then stores the preferences. Overrides
// must name a real source of an installed plugin; legacy keys (a bare source
// id) are rewritten to their full names first.
func (s *Service) SavePrefs(ctx context.Context, p Prefs) error {
	list, err := s.Client.Plugins(ctx)
	if err != nil {
		return err
	}
	p.Overrides = NormalizeOverrides(list, p.Overrides)
	if err := p.Validate(); err != nil {
		return err
	}
	if p.TTSPlugin != "" {
		tts, err := s.Client.Plugin(ctx, p.TTSPlugin, "tts")
		if err != nil {
			return ErrBadPrefs
		}
		engineID, err := s.Client.SelectedEngine(ctx, tts)
		if err != nil {
			return err
		}
		m, ok := ModelFor(tts.Meta.Voice, engineID)
		if !ok || !m.Allows(p.TTSVoice) {
			return ErrBadPrefs
		}
		if tts.Meta.Voice.Runtime == "remote" && !s.Client.RemoteReady(ctx, tts) {
			return ErrNotReady
		}
	}
	if p.STTPlugin != "" {
		if _, err := s.Client.Plugin(ctx, p.STTPlugin, "stt"); err != nil {
			return ErrBadPrefs
		}
	}
	for key := range p.Overrides {
		if _, _, _, ok := resolveOverride(list, key); !ok {
			return fmt.Errorf("%w: unknown source %q", ErrBadPrefs, key)
		}
	}
	return s.Prefs.Save(ctx, p)
}

// StartDownload queues the selected engine's files for download from its
// sources (or the user's overrides). approved must list every host that will
// be contacted.
func (s *Service) StartDownload(ctx context.Context, pluginID string, approved []string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	engineID, err := s.Client.SelectedEngine(ctx, p)
	if err != nil {
		return err
	}
	return s.StartEngineDownload(ctx, pluginID, engineID, approved)
}

// StartEngineDownload queues one named engine's files for download. An empty
// engineID means the flat model; for a multi-engine plugin it is refused with
// ErrNotConfigured, so a download never starts on an engine nobody chose.
func (s *Service) StartEngineDownload(ctx context.Context, pluginID, engineID string, approved []string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	if engineID == "" && p.Meta.Voice != nil && len(p.Meta.Voice.Engines) > 0 {
		return ErrNotConfigured
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok {
		return ErrNotFound
	}
	prefs, err := s.Prefs.Get(ctx)
	if err != nil {
		return err
	}
	prefs, err = s.NormalizedPrefs(ctx, prefs)
	if err != nil {
		return err
	}
	return s.Downloads.Start(p.ID, m, prefs.Overrides, approved)
}

// NormalizedPrefs returns the prefs with legacy override keys (a bare source
// id) rewritten to their full names, so every reader — the settings page, the
// downloader — sees one key shape.
func (s *Service) NormalizedPrefs(ctx context.Context, p Prefs) (Prefs, error) {
	list, err := s.Client.Plugins(ctx)
	if err != nil {
		return p, err
	}
	p.Overrides = NormalizeOverrides(list, p.Overrides)
	// A saved voice must belong to the engine the plugin currently resolves.
	// An engine changed outside the voice page — a plugin update, the generic
	// settings page — must not leave prefs pointing at a voice the active
	// engine does not offer; drop it at read time so speaking never hands an
	// invalid voice to the module.
	if p.TTSPlugin != "" && p.TTSVoice != "" {
		if tts, err := s.Client.Plugin(ctx, p.TTSPlugin, "tts"); err == nil {
			if engineID, err := s.Client.SelectedEngine(ctx, tts); err == nil {
				if m, ok := ModelFor(tts.Meta.Voice, engineID); ok && !m.Allows(p.TTSVoice) {
					p.TTSVoice = ""
				}
			}
		}
	}
	return p, nil
}

// SetEngine saves the engine choice of a multi-engine plugin on its first
// enabled instance, through the same schema-checked settings path as every
// other instance setting. A saved voice the new engine does not offer is
// cleared, so the preferences never point at a voice the engine lacks.
func (s *Service) SetEngine(ctx context.Context, pluginID, engineID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	v := p.Meta.Voice
	if v == nil || len(v.Engines) == 0 {
		return fmt.Errorf("%w: the plugin has no engines", ErrBadPrefs)
	}
	e := v.Engine(engineID)
	if e == nil {
		return fmt.Errorf("%w: unknown engine %q", ErrBadPrefs, engineID)
	}
	instances, err := s.Client.InstancesOf(ctx, pluginID)
	if err != nil {
		return err
	}
	instanceID := ""
	for _, in := range instances {
		if in.Enabled {
			instanceID = in.ID
			break
		}
	}
	if instanceID == "" {
		return fmt.Errorf("%w: the plugin has no enabled instance", ErrBadPrefs)
	}
	if _, err := s.Client.SaveInstanceSettings(ctx, instanceID, map[string]any{v.EngineSetting: engineID}); err != nil {
		return err
	}
	prefs, err := s.Prefs.Get(ctx)
	if err != nil {
		return err
	}
	if prefs.TTSPlugin == pluginID && prefs.TTSVoice != "" && !e.Allows(prefs.TTSVoice) {
		prefs.TTSVoice = ""
		if err := s.Prefs.Save(ctx, prefs); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFiles removes the selected engine's cached files unless they are
// downloading.
func (s *Service) DeleteFiles(ctx context.Context, pluginID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	engineID, err := s.Client.SelectedEngine(ctx, p)
	if err != nil {
		return err
	}
	return s.DeleteEngineFiles(ctx, pluginID, engineID)
}

// DeleteEngineFiles removes one named engine's cached files unless they are
// downloading.
func (s *Service) DeleteEngineFiles(ctx context.Context, pluginID, engineID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok {
		return ErrNotFound
	}
	if s.Downloads.Active(m.key(p.ID)) {
		return ErrBusy
	}
	return s.Files.Delete(p.ID, m)
}

// CancelDownload removes the selected engine's model from the queue or stops
// it when it is running. A stopped download keeps its partial file.
func (s *Service) CancelDownload(ctx context.Context, pluginID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	engineID, err := s.Client.SelectedEngine(ctx, p)
	if err != nil {
		return err
	}
	return s.CancelEngineDownload(ctx, pluginID, engineID)
}

// CancelEngineDownload removes one named engine's model from the download
// queue or stops it when it is running.
func (s *Service) CancelEngineDownload(ctx context.Context, pluginID, engineID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok {
		return ErrNotFound
	}
	return s.Downloads.Cancel(m.key(p.ID))
}

// Asset opens one pinned, hash-verified file of a plugin for serving. For a
// multi-engine plugin rest starts with the engine id; for a flat plugin it is
// the pinned path alone.
func (s *Service) Asset(ctx context.Context, pluginID, rest string) (*os.File, os.FileInfo, error) {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return nil, nil, ErrNotFound
	}
	engineID, rel := "", rest
	if len(p.Meta.Voice.Engines) > 0 {
		var ok bool
		engineID, rel, ok = strings.Cut(rest, "/")
		if !ok {
			return nil, nil, ErrNotFound
		}
	}
	m, ok := ModelFor(p.Meta.Voice, engineID)
	if !ok {
		return nil, nil, ErrNotFound
	}
	return s.Files.Open(p.ID, m, rel)
}
