// This file defines the `cards:` block of plugin metadata: the widgets a
// plugin can return to the chat (see docs/cards.md). A plugin declares each
// template by name and points at an HTML file shipped with it. The core never
// learns what a card means; it checks the template, fills it with the data the
// plugin returns and draws it in a sandboxed frame.
package pluginmeta

import (
	"fmt"
	"regexp"
	"slices"
	"unicode/utf8"

	"falco/internal/cards"
)

// MaxCardTemplates is the most card templates one plugin may declare.
const MaxCardTemplates = 8

// CardAdapters lists the adapters that pass plugin cards on to the chat.
var CardAdapters = []string{"mcp", "calendar", "channel"}

// CardTemplate declares one card template of a plugin.
type CardTemplate struct {
	// Name is how a tool reply refers to the template: lowercase letters, digits, underscores.
	Name string `yaml:"name"`
	// File is the HTML snippet shipped with the plugin (no html, head or body tags).
	File string `yaml:"file"`
	// Height is the card's preferred height in pixels; the chat never shows it taller than it is wide.
	Height int `yaml:"height"`
	// Description says in plain words what the card shows; the installer sees it.
	Description string `yaml:"description"`
}

var (
	cardNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	cardFilePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,59}\.html$`)
)

// validateCards checks the cards block.
func (m *Metadata) validateCards() error {
	if len(m.Cards) > 0 && !slices.Contains(CardAdapters, m.Adapter) {
		return fmt.Errorf("cards: the %s adapter does not return cards", m.Adapter)
	}
	if len(m.Cards) > MaxCardTemplates {
		return fmt.Errorf("cards: at most %d templates", MaxCardTemplates)
	}
	names, files := map[string]bool{}, map[string]bool{}
	for _, c := range m.Cards {
		if !cardNamePattern.MatchString(c.Name) {
			return fmt.Errorf("cards: name %q must be 1 to 32 lowercase letters, digits or underscores, starting with a letter", c.Name)
		}
		if !cardFilePattern.MatchString(c.File) {
			return fmt.Errorf("cards: file %q must be a lowercase .html file name", c.File)
		}
		if names[c.Name] || files[c.File] {
			return fmt.Errorf("cards: duplicate name or file for %q", c.Name)
		}
		names[c.Name], files[c.File] = true, true
		if c.Height != 0 && (c.Height < cards.MinHeight || c.Height > cards.MaxHeight) {
			return fmt.Errorf("cards: height of %q must be %d to %d", c.Name, cards.MinHeight, cards.MaxHeight)
		}
		if len(c.Description) > 200 || !utf8.ValidString(c.Description) {
			return fmt.Errorf("cards: description of %q must be plain text of at most 200 bytes", c.Name)
		}
	}
	return nil
}

// ValidCardFile reports whether name is an allowed card template file name.
func ValidCardFile(name string) bool { return cardFilePattern.MatchString(name) }

// CardFiles returns the file names the cards block refers to.
func (m *Metadata) CardFiles() []string {
	out := make([]string, 0, len(m.Cards))
	for _, c := range m.Cards {
		out = append(out, c.File)
	}
	return out
}
