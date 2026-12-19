// This file keeps the card templates the chat agent writes itself and turns
// them, or one-time inline HTML, into cards in a conversation. A template
// never holds data: the data is given each time a card is shown.
package cards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// nameRe is the form of a saved template name.
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// AgentSource is the source recorded on cards the agent made.
const AgentSource = "agent"

// checkName validates a template name.
func checkName(name string) error {
	if !nameRe.MatchString(name) {
		return invalid("template name must be 1 to %d lowercase letters, digits or underscores, starting with a letter", MaxTemplateName)
	}
	return nil
}

// SaveTemplate stores a new template (replace false) or changes an existing
// one (replace true). The template is checked first; the returned Template
// lists the data fields it reads and any warnings come back as an error only
// for real problems.
func (s *Service) SaveTemplate(ctx context.Context, name, description, html string, height int, replace bool) (Template, error) {
	if err := checkName(name); err != nil {
		return Template{}, err
	}
	if len(description) > 512 {
		return Template{}, invalid("description is too long")
	}
	// Known secrets are removed from what is stored. The cleaned template is
	// checked, so a replaced value cannot leave it broken.
	var err error
	if html, err = s.redactText(html); err != nil {
		return Template{}, invalid("template could not be checked for secrets")
	}
	if description, err = s.redactText(description); err != nil {
		return Template{}, invalid("description could not be checked for secrets")
	}
	info, err := Lint(html)
	if err != nil {
		return Template{}, err
	}
	height = clampHeight(height)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_card_templates WHERE name = ?)`, name).Scan(&exists); err != nil {
		return Template{}, fmt.Errorf("check template: %w", err)
	}
	switch {
	case replace && !exists:
		return Template{}, ErrNotFound
	case !replace && exists:
		return Template{}, ErrExists
	}
	if !exists {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM agent_card_templates`).Scan(&n); err != nil {
			return Template{}, fmt.Errorf("count templates: %w", err)
		}
		if n >= MaxTemplates {
			return Template{}, fmt.Errorf("%w: at most %d saved templates; delete one first", ErrLimit, MaxTemplates)
		}
		_, err = s.db.ExecContext(ctx, `INSERT INTO agent_card_templates(name, description, html, height, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			name, description, html, height, now, now)
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE agent_card_templates SET description = ?, html = ?, height = ?, updated_at = ? WHERE name = ?`,
			description, html, height, now, name)
	}
	if err != nil {
		return Template{}, fmt.Errorf("save template: %w", err)
	}
	return Template{Name: name, Description: description, Height: height, Fields: info.Fields, UpdatedAt: now}, nil
}

// GetTemplate returns one saved template with its HTML.
func (s *Service) GetTemplate(ctx context.Context, name string) (Template, error) {
	var t Template
	err := s.db.QueryRowContext(ctx, `SELECT name, description, html, height, updated_at FROM agent_card_templates WHERE name = ?`, name).
		Scan(&t.Name, &t.Description, &t.HTML, &t.Height, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Template{}, ErrNotFound
	}
	if err != nil {
		return Template{}, fmt.Errorf("read template: %w", err)
	}
	if info, err := Lint(t.HTML); err == nil {
		t.Fields = info.Fields
	}
	return t, nil
}

// Templates lists the saved templates by name. withHTML includes their HTML.
func (s *Service) Templates(ctx context.Context, withHTML bool) ([]Template, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, description, html, height, updated_at FROM agent_card_templates ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	defer rows.Close()
	out := []Template{}
	for rows.Next() {
		var t Template
		if err := rows.Scan(&t.Name, &t.Description, &t.HTML, &t.Height, &t.UpdatedAt); err != nil {
			return nil, fmt.Errorf("read template: %w", err)
		}
		if info, err := Lint(t.HTML); err == nil {
			t.Fields = info.Fields
		}
		if !withHTML {
			t.HTML = ""
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteTemplate removes a saved template. Cards already made from it keep
// their snapshot.
func (s *Service) DeleteTemplate(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM agent_card_templates WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("delete template: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Show makes a card for the chat agent in a conversation. Give template (a
// saved name) or html (a one-time template that lives and dies with the
// conversation), never both.
func (s *Service) Show(ctx context.Context, conversationID, template, html string, height int, label string, data json.RawMessage) (Card, error) {
	if (template == "") == (html == "") {
		return Card{}, invalid("give either template (a saved name) or html (a one-time template)")
	}
	if template != "" {
		t, err := s.GetTemplate(ctx, template)
		if err != nil {
			return Card{}, err
		}
		html, height = t.HTML, t.Height
	}
	return s.Create(ctx, Card{ConversationID: conversationID, Source: AgentSource, Template: template,
		Label: label, HTML: html, Height: height, Data: data})
}
