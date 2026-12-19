// Package cards stores and serves cards: small widgets shown inside a chat.
//
// A card is a snapshot: the template's HTML and the data it was filled with
// are copied into the cards table when the card is made, so it looks the same
// later and never reads live data. A template either comes from a plugin (a
// file shipped with it, declared in its metadata) or is written by the chat
// agent. Templates never hold data. The core does not know what any card
// means; it checks, stores and draws. See docs/cards.md.
package cards

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Limits on what is kept.
const (
	MaxPerConversation = 200
	MaxPerCall         = 4
	MaxLabelBytes      = 120
	MaxTemplates       = 50
	MaxTemplateName    = 32
)

// Errors returned by the service.
var (
	ErrNotFound = errors.New("cards: not found")
	ErrExists   = errors.New("cards: a template with this name already exists")
	ErrLimit    = errors.New("cards: limit reached")
)

// PluginTemplate is a card template a plugin ships.
type PluginTemplate struct {
	HTML   string
	Height int
	// Plugin is the plugin's display name, shown as the card's source.
	Plugin string
}

// PluginSource finds the templates a plugin declared. ok is false when the
// plugin has no such template.
type PluginSource interface {
	PluginTemplate(ctx context.Context, pluginID, version, name string) (t PluginTemplate, ok bool, err error)
}

// Card is one stored card.
type Card struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"-"`
	WorkerID       string          `json:"worker_id,omitempty"`
	Source         string          `json:"source"`
	Template       string          `json:"template"`
	Label          string          `json:"label"`
	HTML           string          `json:"-"`
	Height         int             `json:"height"`
	Data           json.RawMessage `json:"-"`
	CreatedAt      string          `json:"created_at"`
}

// Template is a saved card template written by the chat agent.
type Template struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	HTML        string   `json:"html,omitempty"`
	Height      int      `json:"height"`
	Fields      []string `json:"fields,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

// Service keeps cards and saved templates in the database.
type Service struct {
	db      *sql.DB
	plugins PluginSource
	origin  func(ctx context.Context, workerID string) (string, error)
	redact  func(string) (string, error)
}

// NewService creates a Service. plugins, origin and redact may be nil: without
// plugins no plugin card is made, without origin worker cards are dropped, and
// without redact nothing is redacted (tests only).
func NewService(db *sql.DB, plugins PluginSource, origin func(ctx context.Context, workerID string) (string, error), redact func(string) (string, error)) *Service {
	return &Service{db: db, plugins: plugins, origin: origin, redact: redact}
}

// clampHeight keeps a declared height within the allowed range. 0 means the
// author set none and becomes AutoHeight.
func clampHeight(h int) int {
	if h == 0 {
		return AutoHeight
	}
	return min(max(h, MinHeight), MaxHeight)
}

// cleanLabel makes a label safe to place inside a ![label](card:ID) marker.
func cleanLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '[' || r == ']' || r == '\n' || r == '\r' || r == '\t' || r < ' ' {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	for len(s) > MaxLabelBytes || !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// newID returns a random 32-character hex ID.
func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// redactText removes known secrets from text; it fails closed.
func (s *Service) redactText(text string) (string, error) {
	if s.redact == nil {
		return text, nil
	}
	return s.redact(text)
}

// redactData removes known secrets from card data. The data is decoded first
// and every key and value is redacted as plain text, so JSON escapes such as
// \" or \u0073 cannot hide a secret from the match; the clean result is
// encoded again.
func (s *Service) redactData(raw []byte) (map[string]any, []byte, error) {
	m, err := ParseData(raw)
	if err != nil {
		return nil, nil, err
	}
	if s.redact == nil {
		return m, raw, nil
	}
	// Numbers are kept as written (json.Number) so a long number is matched exactly.
	var exact map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&exact); err != nil {
		return nil, nil, invalid("data must be a JSON object")
	}
	clean, err := s.redactValue(exact)
	if err != nil {
		return nil, nil, invalid("data could not be checked for secrets")
	}
	out, err := json.Marshal(clean)
	if err != nil {
		return nil, nil, invalid("data must be a JSON object")
	}
	m, err = ParseData(out)
	if err != nil {
		return nil, nil, err
	}
	return m, out, nil
}

// redactValue redacts every string, key and number inside a decoded JSON value.
func (s *Service) redactValue(v any) (any, error) {
	switch v := v.(type) {
	case string:
		return s.redactText(v)
	case json.Number:
		t, err := s.redactText(v.String())
		if err != nil {
			return nil, err
		}
		if t != v.String() {
			return t, nil
		}
		return v, nil
	case []any:
		for i := range v {
			r, err := s.redactValue(v[i])
			if err != nil {
				return nil, err
			}
			v[i] = r
		}
		return v, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			nk, err := s.redactText(k)
			if err != nil {
				return nil, err
			}
			r, err := s.redactValue(e)
			if err != nil {
				return nil, err
			}
			out[nk] = r
		}
		return out, nil
	}
	return v, nil
}

// safeLabel redacts a label, cleans it for use in a marker, and redacts the
// cleaned text again. Redacting the raw text first means cleaning (which
// changes spaces and brackets and cuts long text) can never hide a secret or
// leave the start of one behind.
func (s *Service) safeLabel(raw string) (string, error) {
	t, err := s.redactText(raw)
	if err != nil {
		return "", err
	}
	return s.redactText(cleanLabel(t))
}

// Create checks and stores a card in a conversation. The template and data are
// proven to fill before anything is written, and known secrets are removed
// from the data, the label and a one-time agent template first.
func (s *Service) Create(ctx context.Context, c Card) (Card, error) {
	if c.ConversationID == "" {
		return Card{}, invalid("a card needs a conversation")
	}
	if c.Source == AgentSource {
		html, err := s.redactText(c.HTML)
		if err != nil {
			return Card{}, invalid("template could not be checked for secrets")
		}
		c.HTML = html
	}
	if _, err := Lint(c.HTML); err != nil {
		return Card{}, err
	}
	m, dataJSON, err := s.redactData(c.Data)
	if err != nil {
		return Card{}, err
	}
	data := string(dataJSON)
	label, err := s.safeLabel(c.Label)
	if err != nil {
		return Card{}, invalid("label could not be checked for secrets")
	}
	if _, err := Render(c.HTML, m); err != nil {
		return Card{}, err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM cards WHERE conversation_id = ?`, c.ConversationID).Scan(&n); err != nil {
		return Card{}, fmt.Errorf("count cards: %w", err)
	}
	if n >= MaxPerConversation {
		return Card{}, fmt.Errorf("%w: a conversation holds at most %d cards", ErrLimit, MaxPerConversation)
	}
	id, err := newID()
	if err != nil {
		return Card{}, fmt.Errorf("make card id: %w", err)
	}
	c.ID, c.Label, c.Data = id, label, json.RawMessage(data)
	c.Height = clampHeight(c.Height)
	c.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO cards(id, conversation_id, worker_id, source, template, label, html, height, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.ConversationID, c.WorkerID, c.Source, c.Template, c.Label, c.HTML, c.Height, string(c.Data), c.CreatedAt); err != nil {
		return Card{}, fmt.Errorf("store card: %w", err)
	}
	return c, nil
}

// Get returns one card with its template and data.
func (s *Service) Get(ctx context.Context, id string) (Card, error) {
	var c Card
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT id, conversation_id, worker_id, source, template, label, html, height, data, created_at
		FROM cards WHERE id = ?`, id).Scan(&c.ID, &c.ConversationID, &c.WorkerID, &c.Source, &c.Template, &c.Label, &c.HTML, &c.Height, &data, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Card{}, ErrNotFound
	}
	if err != nil {
		return Card{}, fmt.Errorf("read card: %w", err)
	}
	c.Data = json.RawMessage(data)
	return c, nil
}

// List returns the cards of a conversation, oldest first, without their
// template or data.
func (s *Service) List(ctx context.Context, conversationID string) ([]Card, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, worker_id, source, template, label, height, created_at
		FROM cards WHERE conversation_id = ? ORDER BY created_at, id`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}
	defer rows.Close()
	out := []Card{}
	for rows.Next() {
		var c Card
		if err := rows.Scan(&c.ID, &c.WorkerID, &c.Source, &c.Template, &c.Label, &c.Height, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("read card: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Collector gathers the cards a plugin returned during one tool call.
type Collector struct {
	mu    sync.Mutex
	items []pending
}

// pending is a card a plugin returned, not yet checked.
type pending struct {
	pluginID string
	version  string
	raw      json.RawMessage
}

type collectorKey struct{}

// WithCollector returns a context that collects plugin cards and the collector.
func WithCollector(ctx context.Context) (context.Context, *Collector) {
	c := &Collector{}
	return context.WithValue(ctx, collectorKey{}, c), c
}

// Extract removes the "cards" field from a plugin's top-level JSON reply and
// hands it to the collector in ctx, if any. The adapters call it on every raw
// reply so an adapter's strict reply check never sees the field. It returns the
// reply unchanged when there is no such field or it is not a JSON object.
func Extract(ctx context.Context, pluginID, version string, out []byte) []byte {
	if !strings.Contains(string(out), `"cards"`) {
		return out
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		return out
	}
	raw, ok := m["cards"]
	if !ok {
		return out
	}
	delete(m, "cards")
	if c, _ := ctx.Value(collectorKey{}).(*Collector); c != nil {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil {
			c.mu.Lock()
			for _, item := range list {
				c.items = append(c.items, pending{pluginID, version, item})
			}
			c.mu.Unlock()
		}
	}
	stripped, err := json.Marshal(m)
	if err != nil {
		return out
	}
	return stripped
}

// cardReply is the shape of one card in a plugin's reply.
type cardReply struct {
	Template string          `json:"template"`
	Label    string          `json:"label"`
	Data     json.RawMessage `json:"data"`
}

// Finish checks and stores the cards a tool call collected and returns the
// text to add to the tool result: one marker line per card for the agent to
// copy into its answer. It returns "" when there is nothing to add. A card
// that fails a check is left out; the rest are kept. Safe on a nil Service.
func (s *Service) Finish(ctx context.Context, c *Collector, workerID string) string {
	if s == nil || c == nil || s.plugins == nil || s.origin == nil {
		return ""
	}
	c.mu.Lock()
	items := append([]pending(nil), c.items...)
	c.mu.Unlock()
	if len(items) == 0 {
		return ""
	}
	conv, err := s.origin(ctx, workerID)
	if err != nil || conv == "" {
		return ""
	}
	var lines []string
	skipped := 0
	for i, it := range items {
		if i >= MaxPerCall {
			skipped += len(items) - i
			break
		}
		var r cardReply
		dec := json.NewDecoder(strings.NewReader(string(it.raw)))
		dec.DisallowUnknownFields()
		if dec.Decode(&r) != nil {
			skipped++
			continue
		}
		t, ok, err := s.plugins.PluginTemplate(ctx, it.pluginID, it.version, r.Template)
		if err != nil || !ok {
			skipped++
			continue
		}
		card, err := s.Create(ctx, Card{ConversationID: conv, WorkerID: workerID, Source: "plugin:" + cleanLabel(t.Plugin),
			Template: r.Template, Label: r.Label, HTML: t.HTML, Height: t.Height, Data: r.Data})
		if err != nil {
			skipped++
			continue
		}
		label := card.Label
		if label == "" {
			label = "Card"
		}
		lines = append(lines, fmt.Sprintf("![%s](card:%s)", label, card.ID))
	}
	var b strings.Builder
	if len(lines) > 0 {
		b.WriteString("\nCards: the plugin made these cards for the user. To show one, write its line alone in your answer, exactly as written:\n")
		b.WriteString(strings.Join(lines, "\n"))
		b.WriteString("\n")
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "(%d card(s) from the plugin were not shown because they failed the card checks.)\n", skipped)
	}
	return b.String()
}
