// Package refs lets the agent point at a stored item (a message, a file, a
// contact) instead of copying it into its reply. The chat turns a pointer
// such as ref:message/12 into a small card and opens the whole item in a
// dialog. This package holds only the neutral card shape and the registry of
// sources; each part of the app registers the types it owns. See docs/refs.md.
package refs

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// ErrNotFound means the type is unknown or no such item exists (or the item
// may not be shown). The two cases look the same to the caller on purpose.
var ErrNotFound = errors.New("refs: not found")

// Limits that keep a card small and safe to draw.
const (
	// MaxBody is the most body text one card carries; longer text is cut.
	MaxBody = 20000
	// PreviewLen is the length of the one-line preview shown in the thread.
	PreviewLen = 160
	maxField   = 500
	maxFields  = 12
)

var (
	typePattern = regexp.MustCompile(`^[a-z]{1,16}$`)
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// Field is one labelled fact on a card, such as From or Date.
type Field struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Media is a file the card can show. Kind "image" is drawn in the dialog;
// anything else is offered as a plain note. URL is always a same-origin path.
type Media struct {
	Kind       string `json:"kind"`
	URL        string `json:"url,omitempty"`
	PreviewURL string `json:"preview_url,omitempty"`
	Name       string `json:"name"`
	Size       int    `json:"size,omitempty"`
}

// Card is the neutral description of one item. Every text is plain text: the
// page draws it as text, never as markup, because it may come from outside.
type Card struct {
	Type string `json:"type"`
	// Name is the label for the card type. Core types leave it empty (the page
	// knows them); a plugin's type carries the label its metadata declares.
	Name      string  `json:"name,omitempty"`
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Subtitle  string  `json:"subtitle,omitempty"`
	Preview   string  `json:"preview,omitempty"`
	Fields    []Field `json:"fields,omitempty"`
	Body      string  `json:"body,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
	Media     *Media  `json:"media,omitempty"`
}

// Source builds the card for one item of a type. It returns ErrNotFound when
// the item is missing or must not be shown.
type Source func(ctx context.Context, id string) (Card, error)

// Registry maps item types to their sources.
type Registry struct {
	mu       sync.RWMutex
	sources  map[string]Source
	fallback FallbackSource
}

// FallbackSource builds the card for an item of a type the registry has no source
// for. It lets plugin-declared types resolve without being registered one by
// one. It returns ErrNotFound for an unknown type or item.
type FallbackSource func(ctx context.Context, typ, id string) (Card, error)

// SetFallback sets the resolver used for types with no registered source.
// Registered (core) types always win, so it can never replace them.
func (r *Registry) SetFallback(f FallbackSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallback = f
}

// New creates an empty registry.
func New() *Registry { return &Registry{sources: map[string]Source{}} }

// Register adds the source for a type. A bad type name is a programming
// error, so it panics at start-up rather than failing later.
func (r *Registry) Register(typ string, src Source) {
	if !typePattern.MatchString(typ) || src == nil {
		panic("refs: invalid registration " + typ)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sources[typ] = src
}

// Resolve returns the card for typ/id. Odd input is refused before any source
// sees it. The card is cleaned so a careless source cannot break the limits.
func (r *Registry) Resolve(ctx context.Context, typ, id string) (Card, error) {
	if !typePattern.MatchString(typ) || !idPattern.MatchString(id) {
		return Card{}, ErrNotFound
	}
	r.mu.RLock()
	src, fallback := r.sources[typ], r.fallback
	r.mu.RUnlock()
	var c Card
	var err error
	switch {
	case src != nil:
		c, err = src(ctx, id)
	case fallback != nil:
		c, err = fallback(ctx, typ, id)
	default:
		return Card{}, ErrNotFound
	}
	if err != nil {
		return Card{}, err
	}
	return clean(c, typ, id), nil
}

// clean forces the type and id, bounds every text and drops empty fields.
func clean(c Card, typ, id string) Card {
	c.Type, c.ID = typ, id
	c.Name = Clip(oneLine(c.Name), 40)
	c.Title = Clip(oneLine(c.Title), maxField)
	c.Subtitle = Clip(oneLine(c.Subtitle), maxField)
	if c.Preview == "" {
		c.Preview = c.Body
	}
	c.Preview = Clip(oneLine(c.Preview), PreviewLen)
	fields := make([]Field, 0, len(c.Fields))
	for _, f := range c.Fields {
		v := Clip(oneLine(f.Value), maxField)
		if f.Label != "" && v != "" && len(fields) < maxFields {
			fields = append(fields, Field{Label: Clip(oneLine(f.Label), 40), Value: v})
		}
	}
	c.Fields = fields
	if len(c.Body) > MaxBody {
		c.Body, c.Truncated = Clip(c.Body, MaxBody), true
	}
	c.Body = strings.ToValidUTF8(c.Body, "")
	return c
}

// oneLine joins all whitespace into single spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Clip cuts s to at most max bytes without splitting a character, adding an
// ellipsis when it cut something.
func Clip(s string, max int) string {
	if len(s) <= max {
		return strings.ToValidUTF8(s, "")
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.ToValidUTF8(s[:cut], "") + "…"
}
