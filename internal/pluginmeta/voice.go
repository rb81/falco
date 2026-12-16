// This file holds the metadata a voice plugin declares: whether it turns text
// into speech (tts) or speech into text (stt), where its runtime lives, the
// voices it offers, the pinned files it needs and what the device must have.
// Everything is validated before a plugin is stored; the voice adapter then
// decides how it is downloaded, served and run. The core never names a model.
package pluginmeta

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Voice is the declaration block of a plugin with adapter "voice".
type Voice struct {
	// Kind is "tts" (text to speech) or "stt" (speech to text).
	Kind string `yaml:"kind"`
	// Runtime says where the model runs: "browser" (a module in the sandboxed
	// frame) or "remote" (a text-to-speech service the plugin calls from the
	// server; tts only). A server-side local runtime can be added later
	// without changing this contract.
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
	// Recommended marks the plugin Falco suggests for its kind. It is used
	// as the choice until the user picks another, and only if it is installed.
	Recommended bool `yaml:"recommended"`
	// Requirements describe what the device needs.
	Requirements VoiceRequirements `yaml:"requirements"`
	// Sources lists where the model files can be downloaded from.
	Sources []VoiceSource `yaml:"sources"`
	// SampleRate (remote only) is the rate in hertz of the 16-bit mono
	// audio the plugin's "speak" operation returns.
	SampleRate int `yaml:"sample_rate"`
	// Tags (remote only) are the expression tags the service understands,
	// such as [laughs]. The core offers them to the agent for the spoken
	// block; it never interprets them.
	Tags []string `yaml:"tags"`
	// Disclosure (remote only) tells the user, before they choose the plugin,
	// what leaves this computer and what does not.
	Disclosure VoiceDisclosure `yaml:"disclosure"`
	// AccountVoices (remote only) says the service has voices of its own that
	// the user can browse (a library, or the account's saved voices). The
	// plugin then implements the "voices" operation, and any voice id of a
	// plain shape is accepted besides the listed ones.
	AccountVoices bool `yaml:"account_voices"`
}

// voiceIDPattern is the shape of a service voice id the core accepts: plain
// letters, digits, dash and underscore only, so an id cannot change a URL.
var voiceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{6,64}$`)

// ValidVoiceID reports whether id has the shape of a service voice id.
func ValidVoiceID(id string) bool { return voiceIDPattern.MatchString(id) }

// Allows reports whether id may be used as this plugin's voice: one it lists,
// or, for a plugin with account voices, any id of a valid shape.
func (v *Voice) Allows(id string) bool {
	for _, c := range v.Voices {
		if c.ID == id {
			return true
		}
	}
	return v.AccountVoices && ValidVoiceID(id)
}

// VoiceDisclosure is the plain statement a remote voice plugin makes about the
// data it sends. The settings page shows it and asks for consent.
type VoiceDisclosure struct {
	Sends   string `yaml:"sends" json:"sends"`
	NotSent string `yaml:"not_sent" json:"not_sent"`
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
	maxVoiceTags    = 24
	// maxDisclosureBytes bounds each half of a remote plugin's disclosure.
	maxDisclosureBytes = 600
	// MaxVoiceModuleBytes bounds the plugin's own browser module.
	MaxVoiceModuleBytes = 4 << 20
	// MaxVoiceSourceBytes bounds the total download of one source.
	MaxVoiceSourceBytes = 2 << 30
)

var (
	voicePathPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}(/[A-Za-z0-9][A-Za-z0-9._-]{0,63}){0,3}$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	languagePattern  = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8}){0,2}$`)
	voiceTagPattern  = regexp.MustCompile(`^\[[a-z]{2,14}( [a-z]{2,14})?\]$`)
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
	if !slices.Contains([]string{"browser", "remote"}, v.Runtime) {
		return fmt.Errorf("voice runtime must be browser or remote")
	}
	if len(v.Version) > 64 || !versionPattern.MatchString(v.Version) {
		return fmt.Errorf("voice version must be semantic versioning")
	}
	if err := validateVoiceChoices(v); err != nil {
		return err
	}
	if v.Runtime == "remote" {
		return validateRemoteVoice(m)
	}
	if v.SampleRate != 0 || len(v.Tags) > 0 || v.Disclosure != (VoiceDisclosure{}) || v.AccountVoices {
		return fmt.Errorf("sample_rate, tags, disclosure and account_voices are only defined for remote voice plugins")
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

// validateRemoteVoice checks a remote text-to-speech plugin: no module, files
// or device needs; a fixed audio format; a plain disclosure; and at least one
// fixed (not setting-driven) destination, so the host it talks to is known
// before anything is saved.
func validateRemoteVoice(m *Metadata) error {
	v := m.Voice
	if v.Kind != "tts" {
		return fmt.Errorf("only text-to-speech plugins can be remote")
	}
	if v.Module != (VoiceFile{}) || len(v.Sources) > 0 || v.Requirements != (VoiceRequirements{}) {
		return fmt.Errorf("a remote voice plugin has no module, sources or requirements")
	}
	if !slices.Contains([]int{16000, 22050, 24000, 44100}, v.SampleRate) {
		return fmt.Errorf("remote voice sample_rate must be 16000, 22050, 24000 or 44100")
	}
	if len(v.Tags) > maxVoiceTags {
		return fmt.Errorf("a remote voice plugin lists at most %d tags", maxVoiceTags)
	}
	seen := map[string]bool{}
	for _, t := range v.Tags {
		if seen[t] || !voiceTagPattern.MatchString(t) {
			return fmt.Errorf("tag %q must be one or two lower-case words in square brackets", t)
		}
		seen[t] = true
	}
	for _, text := range []string{v.Disclosure.Sends, v.Disclosure.NotSent} {
		if strings.TrimSpace(text) == "" || len(text) > maxDisclosureBytes || !utf8.ValidString(text) {
			return fmt.Errorf("a remote voice plugin must state what it sends and what it does not (up to %d bytes each)", maxDisclosureBytes)
		}
	}
	if !slices.Contains(m.Permissions.Helpers, "http") || len(m.Permissions.Destinations) == 0 {
		return fmt.Errorf("a remote voice plugin needs the http helper and fixed destinations")
	}
	for _, d := range m.Permissions.Destinations {
		if d.URL == nil || d.FromSetting != nil {
			return fmt.Errorf("a remote voice plugin's destinations must be fixed addresses, not settings")
		}
	}
	return nil
}

// RemoteHosts returns the host names a remote voice plugin sends text to, for
// the consent text. Other plugins return nil.
func (v *Voice) RemoteHosts(m *Metadata) []string {
	if v == nil || v.Runtime != "remote" {
		return nil
	}
	var out []string
	for _, d := range m.Permissions.Destinations {
		if d.URL != nil {
			if u, err := url.Parse(*d.URL); err == nil && u.Host != "" && !slices.Contains(out, u.Host) {
				out = append(out, u.Host)
			}
		}
	}
	return out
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
