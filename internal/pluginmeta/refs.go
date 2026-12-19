// This file defines the `refs:` block of plugin metadata: the kinds of item a
// plugin can show as a card in the chat (see docs/refs.md). The plugin only
// names a kind and gives it a label. The core decides which adapters may do
// this, which names are taken, and how the card is fetched, bounded and drawn.
package pluginmeta

import (
	"fmt"
	"regexp"
	"slices"
	"unicode"
	"unicode/utf8"
)

// Bounds for the refs declaration.
const (
	// MaxRefTypes is the most card types one plugin may declare.
	MaxRefTypes = 8
	// MaxRefNameBytes bounds the label shown on a card.
	MaxRefNameBytes = 40
)

// Ref declares one kind of item the plugin can show as a card.
type Ref struct {
	// Type is the TYPE in ![label](ref:TYPE/ID): 1 to 16 lowercase letters.
	Type string `yaml:"type"`
	// Name is the plain-text label drawn at the top of the card, such as "Event".
	Name string `yaml:"name"`
}

// refsAdapters are the adapters whose plugins may declare card types. Model,
// voice and tool-server plugins hold no items a user would open as a card.
var refsAdapters = []string{"channel", "calendar"}

// RefsAllowed reports whether plugins of the adapter may declare card types.
func RefsAllowed(adapter string) bool { return slices.Contains(refsAdapters, adapter) }

// ReservedRefTypes are the card types the core owns. A plugin cannot declare
// them, so it can never replace how a message, a file or a contact is shown.
var ReservedRefTypes = []string{"message", "contact", "file", "artifact"}

var refTypePattern = regexp.MustCompile(`^[a-z]{1,16}$`)

// validateRefs checks the refs block.
func (m *Metadata) validateRefs() error {
	if len(m.Refs) == 0 {
		return nil
	}
	if !RefsAllowed(m.Adapter) {
		return fmt.Errorf("refs: plugins of the %s adapter cannot declare card types", m.Adapter)
	}
	if len(m.Refs) > MaxRefTypes {
		return fmt.Errorf("refs: at most %d card types", MaxRefTypes)
	}
	seen := map[string]bool{}
	for _, r := range m.Refs {
		if !refTypePattern.MatchString(r.Type) {
			return fmt.Errorf("refs: type %q must be 1 to 16 lowercase letters", r.Type)
		}
		if slices.Contains(ReservedRefTypes, r.Type) {
			return fmt.Errorf("refs: type %q belongs to the core", r.Type)
		}
		if seen[r.Type] {
			return fmt.Errorf("refs: duplicate type %q", r.Type)
		}
		seen[r.Type] = true
		if r.Name == "" || len(r.Name) > MaxRefNameBytes || !utf8.ValidString(r.Name) || hasControl(r.Name) {
			return fmt.Errorf("refs: name of %q must be plain text of 1 to %d bytes", r.Type, MaxRefNameBytes)
		}
	}
	return nil
}

// hasControl reports whether s holds a control character (such as a newline).
func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// RefName returns the label declared for a card type, if the plugin declares it.
func (m *Metadata) RefName(typ string) (string, bool) {
	for _, r := range m.Refs {
		if r.Type == typ {
			return r.Name, true
		}
	}
	return "", false
}
