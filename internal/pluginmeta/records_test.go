// This file tests the `records:` metadata block: valid declarations, the
// default class, every bound, and the upgrade comparison.
package pluginmeta

import (
	"fmt"
	"strings"
	"testing"
)

const recordsHead = `id: notes
name: Notes
version: 1.0.0
adapter: channel
purpose: Keep notes.
identifiers: [email]
permissions:
  helpers: [log]
`

// TestRecordsMetadata checks a valid block, the default class and the cases the parser must refuse.
func TestRecordsMetadata(t *testing.T) {
	good := recordsHead + "records:\n  notes:\n    fields:\n      body: { class: content, type: string }\n      owner: { type: string }\n      score: { class: data, type: number }\n"
	m, err := Parse(strings.NewReader(plugin(good)))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Records["notes"].Fields["owner"].Class; got != ClassDataField {
		t.Fatalf("default class: %q", got)
	}
	if got := JoinFields(m.Records.ContentFields()); got != "notes.body" {
		t.Fatalf("content fields: %q", got)
	}
	if got := JoinFields(m.Records.DataFields()); got != "notes.owner, notes.score" {
		t.Fatalf("data fields: %q", got)
	}

	many := recordsHead + "records:\n"
	for i := 0; i <= MaxRecordCollections; i++ {
		many += fmt.Sprintf("  c%d:\n    fields:\n      f: { type: string }\n", i)
	}
	wide := recordsHead + "records:\n  c:\n    fields:\n"
	for i := 0; i <= MaxRecordFields; i++ {
		wide += fmt.Sprintf("      f%d: { type: string }\n", i)
	}
	bad := map[string]string{
		"unknown class":     recordsHead + "records:\n  c:\n    fields:\n      f: { class: public, type: string }\n",
		"unknown type":      recordsHead + "records:\n  c:\n    fields:\n      f: { type: blob }\n",
		"missing type":      recordsHead + "records:\n  c:\n    fields:\n      f: { class: data }\n",
		"content number":    recordsHead + "records:\n  c:\n    fields:\n      f: { class: content, type: number }\n",
		"bad collection":    recordsHead + "records:\n  Bad-Name:\n    fields:\n      f: { type: string }\n",
		"bad field":         recordsHead + "records:\n  c:\n    fields:\n      F: { type: string }\n",
		"no fields":         recordsHead + "records:\n  c:\n    fields: {}\n",
		"unknown key":       recordsHead + "records:\n  c:\n    fields:\n      f: { type: string, indexed: true }\n",
		"too many cols":     many,
		"too many fields":   wide,
		"wrong adapter":     strings.Replace(recordsHead, "adapter: channel", "adapter: inference", 1) + "records:\n  c:\n    fields:\n      f: { type: string }\n",
		"duplicate field":   recordsHead + "records:\n  c:\n    fields:\n      f: { type: string }\n      f: { type: string }\n",
		"duplicate collect": recordsHead + "records:\n  c:\n    fields:\n      f: { type: string }\n  c:\n    fields:\n      f: { type: string }\n",
	}
	for name, src := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(src))); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

// TestRecordChanges checks which fields an upgrade newly exposes to search.
func TestRecordChanges(t *testing.T) {
	col := func(fields map[string]string) Records {
		f := map[string]RecordField{}
		for name, class := range fields {
			f[name] = RecordField{Class: class, Type: TypeString}
		}
		return Records{"c": {Fields: f}}
	}
	old := col(map[string]string{"a": ClassContentField, "b": ClassDataField, "gone": ClassContentField})
	next := col(map[string]string{"a": ClassContentField, "b": ClassContentField, "c": ClassContentField, "gone": ClassDataField})
	added, removed := RecordChanges(old, next)
	if JoinFields(added) != "c.b, c.c" || JoinFields(removed) != "c.gone" {
		t.Fatalf("added %v removed %v", added, removed)
	}
	if a, r := RecordChanges(nil, nil); len(a)+len(r) != 0 {
		t.Fatal("no records, no changes")
	}
}
