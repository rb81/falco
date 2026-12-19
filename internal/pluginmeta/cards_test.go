// Tests for the cards block of plugin metadata.
package pluginmeta

import (
	"strings"
	"testing"
)

// TestCardsBlock checks a valid block parses and every malformed one is refused.
func TestCardsBlock(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(example + "cards:\n  - name: agenda\n    file: agenda.html\n    height: 300\n    description: Today\n")))
	if err != nil || len(m.Cards) != 1 || m.Cards[0].Name != "agenda" || m.CardFiles()[0] != "agenda.html" {
		t.Fatalf("parse: %v %+v", err, m.Cards)
	}
	for name, block := range map[string]string{
		"bad name":   "cards:\n  - name: Agenda\n    file: a.html\n",
		"bad file":   "cards:\n  - name: a\n    file: ../a.html\n",
		"not html":   "cards:\n  - name: a\n    file: a.js\n",
		"duplicate":  "cards:\n  - name: a\n    file: a.html\n  - name: a\n    file: b.html\n",
		"low height": "cards:\n  - name: a\n    file: a.html\n    height: 5\n",
	} {
		if _, err := Parse(strings.NewReader(plugin(example + block))); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
