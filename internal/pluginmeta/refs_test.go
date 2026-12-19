// This file tests the `refs:` metadata block: a valid declaration and every
// case the parser must refuse.
package pluginmeta

import (
	"strings"
	"testing"
)

// TestRefsMetadata checks a valid block and the refused ones.
func TestRefsMetadata(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(recordsHead + "refs:\n  - { type: note, name: Note }\n  - { type: thread, name: Thread }\n")))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := m.RefName("note"); !ok || name != "Note" {
		t.Fatalf("RefName: %q %v", name, ok)
	}
	if _, ok := m.RefName("other"); ok {
		t.Fatal("undeclared type found")
	}
	bad := map[string]string{
		"reserved":       "refs:\n  - { type: contact, name: Contact }\n",
		"bad type":       "refs:\n  - { type: Note1, name: Note }\n",
		"long type":      "refs:\n  - { type: abcdefghijklmnopq, name: Note }\n",
		"empty name":     "refs:\n  - { type: note, name: '' }\n",
		"newline name":   "refs:\n  - { type: note, name: \"a\\nb\" }\n",
		"long name":      "refs:\n  - { type: note, name: " + strings.Repeat("x", MaxRefNameBytes+1) + " }\n",
		"duplicate":      "refs:\n  - { type: note, name: A }\n  - { type: note, name: B }\n",
		"unknown key":    "refs:\n  - { type: note, name: A, icon: mail }\n",
		"too many types": "refs:\n" + strings.Repeat("  - { type: a, name: A }\n", MaxRefTypes+1),
	}
	for name, block := range bad {
		if _, err := Parse(strings.NewReader(plugin(recordsHead + block))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	wrong := strings.Replace(recordsHead, "adapter: channel", "adapter: inference", 1) + "refs:\n  - { type: note, name: Note }\n"
	if _, err := Parse(strings.NewReader(plugin(wrong))); err == nil {
		t.Error("inference adapter accepted refs")
	}
}
