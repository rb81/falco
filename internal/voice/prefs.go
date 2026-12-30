// This file stores the user's voice choices: which speech and recognition
// plugins to use, the voice, the speaking speed and any download-source
// override. It is one small row; every value is checked before it is saved.
package voice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Bounds for preferences.
const (
	MinSpeed = 0.5
	MaxSpeed = 2.0
)

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	voiceIDShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// Prefs are the saved choices. Overrides maps a source's full name (see
// OverrideKey) to a replacement base URL; hashes are still enforced for every
// file it serves.
type Prefs struct {
	TTSPlugin string            `json:"tts_plugin"`
	TTSVoice  string            `json:"tts_voice"`
	STTPlugin string            `json:"stt_plugin"`
	Speed     float64           `json:"speed"`
	Overrides map[string]string `json:"overrides"`
	// Enabled turns voice mode on or off: the microphone button in a chat shows
	// only while it is on. It is separate from the model choices, so read-aloud
	// keeps working while voice mode is off, as long as a speaking voice is set.
	Enabled bool `json:"enabled"`
	// ReplyDepth is "deep" (the model thinks as it normally does) or "fast"
	// (it is asked to think less, so spoken answers start sooner). Empty means
	// deep.
	ReplyDepth string `json:"reply_depth"`
}

// Reply depths.
const (
	DepthDeep = "deep"
	DepthFast = "fast"
)

// PrefsStore reads and writes the preferences row.
type PrefsStore struct{ db *sql.DB }

// NewPrefsStore creates a store over an open, migrated database.
func NewPrefsStore(db *sql.DB) *PrefsStore { return &PrefsStore{db: db} }

// Get returns the saved preferences, or the defaults when none were saved.
// Voice mode is off by default: it is turned on in Settings, Voice.
func (s *PrefsStore) Get(ctx context.Context) (Prefs, error) {
	p := Prefs{Speed: 1, Overrides: map[string]string{}, ReplyDepth: DepthDeep}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT tts_plugin, tts_voice, stt_plugin, speed, overrides_json FROM voice_prefs WHERE id = 1`).
		Scan(&p.TTSPlugin, &p.TTSVoice, &p.STTPlugin, &p.Speed, &raw)
	if depthErr := s.db.QueryRowContext(ctx, `SELECT reply_depth FROM voice_options WHERE id = 1`).Scan(&p.ReplyDepth); depthErr != nil && !errors.Is(depthErr, sql.ErrNoRows) {
		return Prefs{}, fmt.Errorf("read voice preferences: %w", depthErr)
	}
	var enabled int
	if modeErr := s.db.QueryRowContext(ctx, `SELECT enabled FROM voice_mode WHERE id = 1`).Scan(&enabled); modeErr != nil && !errors.Is(modeErr, sql.ErrNoRows) {
		return Prefs{}, fmt.Errorf("read voice preferences: %w", modeErr)
	}
	p.Enabled = enabled != 0
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return Prefs{}, fmt.Errorf("read voice preferences: %w", err)
	}
	if json.Unmarshal([]byte(raw), &p.Overrides) != nil || p.Overrides == nil {
		p.Overrides = map[string]string{}
	}
	return p, nil
}

// Saved reports whether any voice choices were ever saved. The recommended
// recognition model is offered only before the first save, so a saved choice
// of no recognition is never replaced by a default later.
func (s *PrefsStore) Saved(ctx context.Context) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM voice_prefs WHERE id = 1`).Scan(&n); err != nil {
		return false, fmt.Errorf("read voice preferences: %w", err)
	}
	return n > 0, nil
}

// Validate checks every field's shape. It does not check that a plugin
// exists; the caller does that against the installed plugins.
func (p Prefs) Validate() error {
	for _, id := range []string{p.TTSPlugin, p.STTPlugin} {
		if id != "" && (len(id) > 128 || !idPattern.MatchString(id)) {
			return errors.New("voice: invalid plugin id")
		}
	}
	if p.TTSVoice != "" && !voiceIDShape.MatchString(p.TTSVoice) {
		return errors.New("voice: invalid voice id")
	}
	if p.ReplyDepth != "" && p.ReplyDepth != DepthDeep && p.ReplyDepth != DepthFast {
		return errors.New("voice: reply depth must be deep or fast")
	}
	if !(p.Speed >= MinSpeed && p.Speed <= MaxSpeed) {
		return fmt.Errorf("voice: speed must be between %.1f and %.1f", MinSpeed, MaxSpeed)
	}
	if len(p.Overrides) > 8 {
		return errors.New("voice: too many source overrides")
	}
	for key, base := range p.Overrides {
		if !validOverrideKey(key) {
			return errors.New("voice: invalid source override key")
		}
		if _, err := ParseBase(base); err != nil {
			return err
		}
	}
	return nil
}

// ParseBase checks a download base URL: https, a host, no credentials, query
// or fragment. It returns the URL with a trailing slash.
func ParseBase(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || strings.Contains(raw, "#") || len(raw) > 512 {
		return nil, errors.New("voice: a source must be an https URL without credentials, query or fragment")
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u, nil
}

// Save validates and stores the preferences.
func (s *PrefsStore) Save(ctx context.Context, p Prefs) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Overrides == nil {
		p.Overrides = map[string]string{}
	}
	raw, err := json.Marshal(p.Overrides)
	if err != nil || len(raw) > 4096 {
		return errors.New("voice: overrides are too large")
	}
	depth := p.ReplyDepth
	if depth == "" {
		depth = DepthDeep
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO voice_options(id, reply_depth) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET reply_depth = excluded.reply_depth`, depth); err != nil {
		return fmt.Errorf("save voice preferences: %w", err)
	}
	enabled := 0
	if p.Enabled {
		enabled = 1
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO voice_mode(id, enabled) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled`, enabled); err != nil {
		return fmt.Errorf("save voice preferences: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO voice_prefs(id, tts_plugin, tts_voice, stt_plugin, speed, overrides_json)
		VALUES (1, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET tts_plugin = excluded.tts_plugin,
		tts_voice = excluded.tts_voice, stt_plugin = excluded.stt_plugin, speed = excluded.speed,
		overrides_json = excluded.overrides_json`, p.TTSPlugin, p.TTSVoice, p.STTPlugin, p.Speed, string(raw))
	if err != nil {
		return fmt.Errorf("save voice preferences: %w", err)
	}
	return nil
}

// ClearPlugin forgets a removed plugin: if it was the chosen speech or
// recognition plugin, that choice is emptied (and the voice with it), so the
// settings never point at something that is gone.
func (s *PrefsStore) ClearPlugin(ctx context.Context, pluginID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE voice_prefs SET tts_plugin = '', tts_voice = '' WHERE id = 1 AND tts_plugin = ?`, pluginID); err != nil {
		return fmt.Errorf("clear voice preferences: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE voice_prefs SET stt_plugin = '' WHERE id = 1 AND stt_plugin = ?`, pluginID); err != nil {
		return fmt.Errorf("clear voice preferences: %w", err)
	}
	return nil
}
