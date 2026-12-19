// This file runs the chat agent's presentation_card tool: listing, saving and
// deleting card templates and showing a card in the conversation. Only the
// chat agent has this tool; workers get cards from plugins. See docs/cards.md.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"falco/internal/cards"
)

// cardTool carries out one presentation_card action. It returns the value for
// the model, whether the call changed anything, and an error whose text tells
// the model what to fix.
func (l *Loop) cardTool(ctx context.Context, conversationID string, raw []byte) (any, bool, error) {
	var a struct {
		Action      string         `json:"action"`
		Name        string         `json:"name"`
		Description string         `json:"description"`
		HTML        string         `json:"html"`
		Height      int            `json:"height"`
		Template    string         `json:"template"`
		Label       string         `json:"label"`
		Data        map[string]any `json:"data"`
	}
	if err := decodeArgs("presentation_card", raw, &a); err != nil {
		return nil, false, err
	}
	a.Name, a.Template = cardName(a.Name), cardName(a.Template)
	if l.cards == nil {
		return nil, false, errors.New("cards are not available")
	}
	switch a.Action {
	case "list":
		if a.Name != "" {
			t, err := l.cards.GetTemplate(ctx, a.Name)
			return t, false, cardErr(err)
		}
		list, err := l.cards.Templates(ctx, false)
		return map[string]any{"templates": list}, false, cardErr(err)
	case "add", "edit":
		if a.Name == "" || a.HTML == "" {
			return nil, false, errors.New("name and html are required")
		}
		t, err := l.cards.SaveTemplate(ctx, a.Name, a.Description, a.HTML, a.Height, a.Action == "edit")
		return map[string]any{"saved": t.Name, "data_fields": t.Fields}, err == nil, cardErr(err)
	case "delete":
		if a.Name == "" {
			return nil, false, errors.New("name is required")
		}
		err := l.cards.DeleteTemplate(ctx, a.Name)
		return map[string]any{"deleted": a.Name}, err == nil, cardErr(err)
	case "show":
		if conversationID == "" {
			return nil, false, errors.New("cards need a conversation")
		}
		if a.Data == nil {
			return nil, false, errors.New("data is required: a JSON object for the template's placeholders (use {} if there are none)")
		}
		data, err := json.Marshal(a.Data)
		if err != nil {
			return nil, false, errors.New("data must be a JSON object")
		}
		c, err := l.cards.Show(ctx, conversationID, a.Template, a.HTML, a.Height, a.Label, data)
		if err != nil {
			return nil, false, cardErr(err)
		}
		label := c.Label
		if label == "" {
			label = "Card"
		}
		return map[string]any{"card_id": c.ID, "marker": fmt.Sprintf("![%s](card:%s)", label, c.ID),
			"next": "Put the marker alone on its own line in your answer to show the card."}, true, nil
	}
	return nil, false, errors.New("action must be list, add, edit, delete or show")
}

// cardFeedback marks a card tool error the model can fix (a bad name, a
// template that fails the rules). It is reported back to the model instead of
// ending the run.
type cardFeedback struct{ err error }

func (e cardFeedback) Error() string { return e.err.Error() }
func (e cardFeedback) Unwrap() error { return e.err }

// cardName lets the model write a name loosely: it is lower-cased and spaces
// or hyphens become underscores, so "Dubai-Weather" works as "dubai_weather".
func cardName(s string) string {
	return strings.ToLower(strings.NewReplacer(" ", "_", "-", "_").Replace(strings.TrimSpace(s)))
}

// cardErr turns a cards error into one the model can act on.
func cardErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cards.ErrNotFound):
		return errors.New("no such template")
	case errors.Is(err, cards.ErrExists):
		return errors.New("a template with this name exists; use edit, or pick another name")
	case errors.Is(err, cards.ErrInvalid), errors.Is(err, cards.ErrLimit):
		return err
	}
	return errors.New("the card could not be saved")
}
