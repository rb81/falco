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

// Module returns a plugin's browser module after checking it against the
// pinned size and SHA-256.
func (s *Service) Module(ctx context.Context, pluginID string) ([]byte, error) {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return nil, ErrNotFound
	}
	b, ok := s.Modules.VoiceModule(pluginID)
	pin := p.Meta.Voice.Module
	sum := sha256.Sum256(b)
	if !ok || int64(len(b)) != pin.Size || hex.EncodeToString(sum[:]) != pin.SHA256 {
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

// info builds the view of one plugin.
func (s *Service) info(ctx context.Context, p plugins.Plugin, prefs Prefs) PluginInfo {
	v := p.Meta.Voice
	if v.Runtime == "remote" {
		return s.remoteInfo(ctx, p)
	}
	_, modErr := s.Module(ctx, p.ID)
	voices := v.Voices
	if voices == nil {
		voices = []pluginmeta.VoiceChoice{}
	}
	srcs := make([]SourceInfo, 0, len(v.Sources))
	for _, src := range v.Sources {
		o := prefs.Overrides[src.ID]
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
	return PluginInfo{
		ID: p.ID, Name: p.Meta.Name, Purpose: p.Meta.Purpose, Kind: v.Kind, Runtime: v.Runtime, Version: v.Version,
		Voices: voices, Requirements: v.Requirements, ModuleOK: modErr == nil, Sources: srcs,
		Status: s.Downloads.Status(p.ID, v),
	}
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
// must name a real source of an installed plugin.
func (s *Service) SavePrefs(ctx context.Context, p Prefs) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.TTSPlugin != "" {
		tts, err := s.Client.Plugin(ctx, p.TTSPlugin, "tts")
		if err != nil {
			return ErrBadPrefs
		}
		if !tts.Meta.Voice.Allows(p.TTSVoice) {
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
	list, err := s.Client.Plugins(ctx)
	if err != nil {
		return err
	}
	for id := range p.Overrides {
		found := false
		for _, pl := range list {
			for _, src := range pl.Meta.Voice.Sources {
				found = found || src.ID == id
			}
		}
		if !found {
			return fmt.Errorf("%w: unknown source %q", ErrBadPrefs, id)
		}
	}
	return s.Prefs.Save(ctx, p)
}

// StartDownload queues a plugin's files for download from its sources (or the
// user's overrides). approved must list every host that will be contacted.
func (s *Service) StartDownload(ctx context.Context, pluginID string, approved []string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	prefs, err := s.Prefs.Get(ctx)
	if err != nil {
		return err
	}
	return s.Downloads.Start(p.ID, p.Meta.Voice, prefs.Overrides, approved)
}

// DeleteFiles removes a plugin's cached files unless they are downloading.
func (s *Service) DeleteFiles(ctx context.Context, pluginID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	if s.Downloads.Active(p.ID) {
		return ErrBusy
	}
	return s.Files.Delete(p.ID)
}

// CancelDownload removes a model's download from the queue or stops it when
// it is running. A stopped download keeps its partial file.
func (s *Service) CancelDownload(ctx context.Context, pluginID string) error {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return ErrNotFound
	}
	return s.Downloads.Cancel(p.ID)
}

// Asset opens one pinned, hash-verified file of a plugin for serving.
func (s *Service) Asset(ctx context.Context, pluginID, rel string) (*os.File, os.FileInfo, error) {
	p, err := s.Client.Plugin(ctx, pluginID, "")
	if err != nil {
		return nil, nil, ErrNotFound
	}
	return s.Files.Open(p.ID, p.Meta.Voice, rel)
}
