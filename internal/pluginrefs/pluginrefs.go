// Package pluginrefs lets a plugin show its own kinds of item as cards in the
// chat (see docs/refs.md). It is the adapter-side door for this feature: the
// plugin only declares a card type in its metadata (`refs:`) and answers one
// read-only operation, `ref`; everything else is decided here.
//
//   - Only enabled, approved instances of adapters that may declare card types
//     are asked, and only for types their plugin declared.
//   - The reply is decoded into a fixed shape (title, subtitle, preview,
//     fields, body). Unknown keys, media and links are dropped, so a plugin
//     cannot make the page load or run anything.
//   - Limits (time, reply size, instances asked) are fixed here. The refs
//     registry then bounds every text again before the page sees it.
//
// This package names adapters and metadata, never a plugin or a vendor.
package pluginrefs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/refs"
)

// Fixed limits for one card request.
const (
	// Operation is the plugin operation that describes one item.
	Operation = "ref"
	// CallTimeout bounds one plugin call.
	CallTimeout = 15 * time.Second
	// MaxReplyBytes bounds the plugin's reply (the body alone may be 20000 bytes).
	MaxReplyBytes = 128 << 10
	// MaxInstances is the most instances asked for one card.
	MaxInstances = 8
	// notFoundPrefix is how a plugin says the item does not exist.
	notFoundPrefix = "ref_not_found:"
)

// Resolver turns a plugin-declared card type and id into a card.
type Resolver struct {
	engine  pluginrt.Engine
	plugins *plugins.Store
	logger  pluginrt.Logger
}

// New creates a Resolver. The logger may be nil.
func New(engine pluginrt.Engine, store *plugins.Store, logger pluginrt.Logger) *Resolver {
	return &Resolver{engine: engine, plugins: store, logger: logger}
}

// wireCard is the only shape accepted from a plugin.
type wireCard struct {
	Title    string       `json:"title"`
	Subtitle string       `json:"subtitle"`
	Preview  string       `json:"preview"`
	Body     string       `json:"body"`
	Fields   []refs.Field `json:"fields"`
}

// wireReply is the plugin's answer: a card, or found=false for a missing item.
type wireReply struct {
	Found *bool     `json:"found"`
	Card  *wireCard `json:"card"`
}

// Resolve asks the instances whose plugin declares typ, in a stable order,
// and returns the first card found. It returns refs.ErrNotFound when no
// instance knows the type or the item. If an instance fails and none finds the
// item, the failure is returned so the caller can tell "gone" from "broken".
func (r *Resolver) Resolve(ctx context.Context, typ, id string) (refs.Card, error) {
	list, err := r.plugins.ListInstances(ctx)
	if err != nil {
		return refs.Card{}, err
	}
	var failure error
	asked := 0
	for _, inst := range list {
		if !inst.Enabled || asked >= MaxInstances {
			continue
		}
		p, err := r.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
		if err != nil || !pluginmeta.RefsAllowed(p.Adapter) {
			continue
		}
		name, ok := p.Meta.RefName(typ)
		if !ok {
			continue
		}
		asked++
		card, err := r.ask(ctx, inst, typ, id)
		switch {
		case err == nil:
			card.Name = name
			return card, nil
		case errors.Is(err, refs.ErrNotFound), errors.Is(err, plugins.ErrUnapproved):
		default:
			failure = err
		}
	}
	if failure != nil {
		return refs.Card{}, failure
	}
	return refs.Card{}, refs.ErrNotFound
}

// ask runs the ref operation on one instance and decodes the reply.
func (r *Resolver) ask(ctx context.Context, inst plugins.Instance, typ, id string) (refs.Card, error) {
	call, settings, err := r.plugins.RuntimeConfig(ctx, inst.ID)
	if err != nil {
		return refs.Card{}, err
	}
	call.Operation = Operation
	call.Request = map[string]any{"type": typ, "id": id, "settings": settings}
	call.Limits = pluginrt.Limits{Timeout: CallTimeout, MaxOutputBytes: MaxReplyBytes}
	call.State = pluginrt.NewMemoryStateStore()
	call.Logger = r.logger
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	resp, err := r.engine.Call(ctx, call)
	if err != nil {
		if strings.Contains(err.Error(), notFoundPrefix) {
			return refs.Card{}, refs.ErrNotFound
		}
		return refs.Card{}, fmt.Errorf("pluginrefs: card request failed")
	}
	return decode(resp.Output)
}

// decode reads a plugin reply into a card. Anything that does not fit the
// fixed shape is rejected, and a card with no title is not a card.
func decode(out []byte) (refs.Card, error) {
	var reply wireReply
	if err := json.Unmarshal(out, &reply); err != nil {
		return refs.Card{}, errors.New("pluginrefs: malformed reply")
	}
	if reply.Found != nil && !*reply.Found {
		return refs.Card{}, refs.ErrNotFound
	}
	if reply.Card == nil || strings.TrimSpace(reply.Card.Title) == "" {
		return refs.Card{}, errors.New("pluginrefs: reply has no card title")
	}
	c := reply.Card
	return refs.Card{Title: c.Title, Subtitle: c.Subtitle, Preview: c.Preview, Body: c.Body, Fields: c.Fields}, nil
}

// Note is the sentence an adapter adds to a tool result so a worker knows
// which card types the plugin can show and can pass the marker on to the chat
// agent in its answer. It uses only
// the validated type and label, never free plugin text. It is empty when the
// plugin declares no types.
func Note(meta pluginmeta.Metadata) string {
	if len(meta.Refs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(meta.Refs))
	for _, r := range meta.Refs {
		parts = append(parts, fmt.Sprintf("%s (%s)", r.Type, r.Name))
	}
	return "To show an item to the user as a card instead of copying it, put ![label](ref:TYPE/ID) on its own line in your answer, with TYPE one of: " +
		strings.Join(parts, ", ") + ", and ID the item's id from this result. Never invent an ID."
}
