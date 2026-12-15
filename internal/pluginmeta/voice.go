// This file holds the metadata a voice plugin declares: whether it turns text
// into speech (tts) or speech into text (stt), where its runtime lives, the
// voices it offers, the pinned files it needs and what the device must have.
// Everything is validated before a plugin is stored; the voice adapter then
// decides how it is downloaded, served and run. The core never names a model.
package pluginmeta

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Voice is the declaration block of a plugin with adapter "voice".
type Voice struct {
	// Kind is "tts" (text to speech) or "stt" (speech to text).
	Kind string `yaml:"kind"`
	// Runtime says where the model runs. Only "browser" exists today; a
	// server-side runtime can be added later without changing this contract.
	Runtime string `yaml:"runtime"`
	// Version is the version of the model and glue, shown in the settings.
	Version string `yaml:"version"`
	// Voices are the choices for tts. An stt plugin lists none.
	Voices []VoiceChoice `yaml:"voices"`
	// Module pins the plugin's browser module, which the host serves.
	Module VoiceFile `yaml:"module"`
	// Prepare says the plugin implements the "prepare" operation (turn text
	// into speakable sentence chunks). Without it the core's default is used.
	Prepare bool `yaml:"prepare"`
	// Requirements describe what the device needs.
	Requirements VoiceRequirements `yaml:"requirements"`
	// Sources lists where the model files can be downloaded from.
	Sources []VoiceSource `yaml:"sources"`
}

// VoiceChoice is one selectable voice.
type VoiceChoice struct {
	ID       string `yaml:"id" json:"id"`
	Label    string `yaml:"label" json:"label"`
	Gender   string `yaml:"gender" json:"gender"`
	Language string `yaml:"language" json:"language"`
}

// VoiceFile pins one file by its SHA-256 digest and exact size. Path is the
// relative path below the source's base URL (empty for the module).
type VoiceFile struct {
	Path   string `yaml:"path"`
	SHA256 string `yaml:"sha256"`
	Size   int64  `yaml:"size"`
}

// VoiceRequirements describe the device. WebGPU is "none", "preferred" or
// "required"; the others are hints the page shows before a download.
type VoiceRequirements struct {
	WebGPU      string `yaml:"webgpu" json:"webgpu"`
	WasmThreads bool   `yaml:"wasm_threads" json:"wasm_threads"`
	MinMemoryMB int    `yaml:"min_memory_mb" json:"min_memory_mb"`
}

// VoiceSource is one place the pinned files can be fetched from. BaseURL plus
// each file path is the download URL. RedirectHosts lists the host patterns
// (exact name or "*.suffix") the source may redirect to, such as a CDN; the
// user sees them before approving. Every byte is checked against the pins.
type VoiceSource struct {
	ID            string      `yaml:"id"`
	BaseURL       string      `yaml:"base_url"`
	Licence       string      `yaml:"licence"`
	Version       string      `yaml:"version"`
	RedirectHosts []string    `yaml:"redirect_hosts"`
	Files         []VoiceFile `yaml:"files"`
}

// Limits for voice declarations.
const (
	maxVoiceChoices = 128
	maxVoiceSources = 4
	maxVoiceFiles   = 64
	// MaxVoiceModuleBytes bounds the plugin's own browser module.
	MaxVoiceModuleBytes = 4 << 20
	// MaxVoiceSourceBytes bounds the total download of one source.
	MaxVoiceSourceBytes = 2 << 30
)

var (
	voicePathPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}(/[A-Za-z0-9][A-Za-z0-9._-]{0,63}){0,3}$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	languagePattern  = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8}){0,2}$`)
	hostPattern      = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

// validateVoice checks a voice plugin's declaration. Other adapters must not
// declare one.
func validateVoice(m *Metadata) error {
	if m.Adapter != "voice" {
		if m.Voice != nil {
			return fmt.Errorf("voice is only defined for the voice adapter")
		}
		return nil
	}
	v := m.Voice
	if v == nil {
		return fmt.Errorf("voice adapter plugins must declare voice")
	}
	if !slices.Contains([]string{"tts", "stt"}, v.Kind) {
		return fmt.Errorf("voice kind must be tts or stt")
	}
	if v.Runtime != "browser" {
		return fmt.Errorf("voice runtime must be browser")
	}
	if len(v.Version) > 64 || !versionPattern.MatchString(v.Version) {
		return fmt.Errorf("voice version must be semantic versioning")
	}
	if err := validateVoiceChoices(v); err != nil {
		return err
	}
	if err := validateVoiceFile(v.Module, false); err != nil || v.Module.Size > MaxVoiceModuleBytes {
		return fmt.Errorf("voice module needs a sha256 and a size of at most %d bytes", MaxVoiceModuleBytes)
	}
	if !slices.Contains([]string{"", "none", "preferred", "required"}, v.Requirements.WebGPU) ||
		v.Requirements.MinMemoryMB < 0 || v.Requirements.MinMemoryMB > 1<<20 {
		return fmt.Errorf("voice requirements are invalid")
	}
	if len(v.Sources) == 0 || len(v.Sources) > maxVoiceSources {
		return fmt.Errorf("voice needs between 1 and %d sources", maxVoiceSources)
	}
	seen := map[string]bool{}
	paths := map[string]bool{}
	for _, s := range v.Sources {
		if seen[s.ID] {
			return fmt.Errorf("duplicate voice source %q", s.ID)
		}
		seen[s.ID] = true
		for _, f := range s.Files {
			if paths[f.Path] {
				return fmt.Errorf("voice file path %q appears in more than one place", f.Path)
			}
			paths[f.Path] = true
		}
		if err := validateVoiceSource(s); err != nil {
			return fmt.Errorf("voice source %q: %w", s.ID, err)
		}
	}
	return nil
}

// validateVoiceChoices checks the voice list: tts needs at least one, stt none.
func validateVoiceChoices(v *Voice) error {
	if len(v.Voices) > maxVoiceChoices || (v.Kind == "tts") != (len(v.Voices) > 0) {
		return fmt.Errorf("a tts plugin lists its voices and an stt plugin lists none")
	}
	seen := map[string]bool{}
	for _, c := range v.Voices {
		if seen[c.ID] || !idPatternUnderscore.MatchString(c.ID) || strings.TrimSpace(c.Label) == "" ||
			len(c.Label) > 128 || !languagePattern.MatchString(c.Language) ||
			!slices.Contains([]string{"", "female", "male", "neutral"}, c.Gender) {
			return fmt.Errorf("each voice needs a unique id, a label, a language and an optional gender")
		}
		seen[c.ID] = true
	}
	return nil
}

var idPatternUnderscore = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// validateVoiceFile checks a pin: a valid lowercase SHA-256 and a positive
// size, plus a safe relative path when one is required.
func validateVoiceFile(f VoiceFile, needPath bool) error {
	if !sha256Pattern.MatchString(f.SHA256) || f.Size <= 0 {
		return fmt.Errorf("file needs a lowercase sha256 and a positive size")
	}
	if needPath && !voicePathPattern.MatchString(f.Path) {
		return fmt.Errorf("file path %q is not a safe relative path", f.Path)
	}
	return nil
}

// validateVoiceSource checks one download source.
func validateVoiceSource(s VoiceSource) error {
	if !idPattern.MatchString(s.ID) || strings.TrimSpace(s.Licence) == "" || len(s.Licence) > 64 ||
		len(s.Version) == 0 || len(s.Version) > 64 {
		return fmt.Errorf("needs an id, a licence and a version")
	}
	if !validURL(s.BaseURL) || !strings.HasPrefix(s.BaseURL, "https://") || strings.ContainsAny(s.BaseURL, "?") {
		return fmt.Errorf("base_url must be an https URL without query or credentials")
	}
	if len(s.RedirectHosts) > 8 {
		return fmt.Errorf("too many redirect hosts")
	}
	for _, h := range s.RedirectHosts {
		if !hostPattern.MatchString(h) {
			return fmt.Errorf("redirect host %q is not a host name or *.suffix", h)
		}
	}
	if len(s.Files) == 0 || len(s.Files) > maxVoiceFiles {
		return fmt.Errorf("needs between 1 and %d files", maxVoiceFiles)
	}
	var total int64
	paths := map[string]bool{}
	for _, f := range s.Files {
		if err := validateVoiceFile(f, true); err != nil {
			return err
		}
		if paths[f.Path] {
			return fmt.Errorf("duplicate file %q", f.Path)
		}
		paths[f.Path] = true
		total += f.Size
	}
	if total > MaxVoiceSourceBytes {
		return fmt.Errorf("files exceed %d bytes in total", int64(MaxVoiceSourceBytes))
	}
	return nil
}
