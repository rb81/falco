// This file defines the `records:` block of plugin metadata: the collections a
// plugin may keep in Falco's record store and, for every field, whether it is
// content or data.
//
//   - content fields are cut into chunks, embedded in the background and can be
//     searched by the agent (as untrusted text);
//   - data fields (the default) stay private: they are never searched, embedded,
//     logged or shown to the agent. Only the plugin can read them back.
//
// The core enforces this, not the plugin. Which adapters may keep records is
// the core's decision (RecordsAllowed), and every bound below is checked here at
// install time and again by the store when records are written.
package pluginmeta

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Field classes.
const (
	// ClassContentField marks a field the agent may search.
	ClassContentField = "content"
	// ClassDataField marks a private field (the default).
	ClassDataField = "data"
)

// Field types.
const (
	TypeString  = "string"
	TypeNumber  = "number"
	TypeBoolean = "boolean"
)

// Bounds for the records declaration and for the records a plugin writes.
const (
	// MaxRecordCollections is the most collections one plugin may declare.
	MaxRecordCollections = 16
	// MaxRecordFields is the most fields one collection may declare.
	MaxRecordFields = 32
	// MaxRecordFieldBytes is the most bytes one string field may hold.
	MaxRecordFieldBytes = 64 << 10
	// MaxRecordBytes is the most bytes one whole record may hold.
	MaxRecordBytes = 256 << 10
	// MaxRecordNameBytes bounds collection and field names.
	MaxRecordNameBytes = 64
)

// Records maps collection names to their declarations.
type Records map[string]Collection

// Collection declares one kind of record a plugin keeps.
type Collection struct {
	Fields map[string]RecordField `yaml:"fields"`
}

// RecordField declares one field of a record.
type RecordField struct {
	// Class is "content" or "data". Empty means data.
	Class string `yaml:"class"`
	// Type is "string", "number" or "boolean". Content fields must be strings.
	Type string `yaml:"type"`
}

// recordsAdapters are the adapters whose plugins may keep records. Plugins that
// only talk to a model, a voice engine or a tool server have no use for them, so
// the core does not offer the store there.
var recordsAdapters = []string{"channel", "calendar", "reading"}

// RecordsAllowed reports whether plugins of the adapter may declare records.
func RecordsAllowed(adapter string) bool { return slices.Contains(recordsAdapters, adapter) }

var recordNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// validateRecords checks the records block and fills in the default class.
func (m *Metadata) validateRecords() error {
	if len(m.Records) == 0 {
		return nil
	}
	if !RecordsAllowed(m.Adapter) {
		return fmt.Errorf("records: plugins of the %s adapter cannot keep records", m.Adapter)
	}
	if len(m.Records) > MaxRecordCollections {
		return fmt.Errorf("records: at most %d collections", MaxRecordCollections)
	}
	for name, col := range m.Records {
		if len(name) > MaxRecordNameBytes || !recordNamePattern.MatchString(name) {
			return fmt.Errorf("records: collection name %q must be lowercase letters, digits and underscores", name)
		}
		if len(col.Fields) == 0 || len(col.Fields) > MaxRecordFields {
			return fmt.Errorf("records: collection %q needs 1 to %d fields", name, MaxRecordFields)
		}
		for fname, f := range col.Fields {
			if len(fname) > MaxRecordNameBytes || !recordNamePattern.MatchString(fname) {
				return fmt.Errorf("records: field name %q in %q must be lowercase letters, digits and underscores", fname, name)
			}
			switch f.Class {
			case "":
				f.Class = ClassDataField
			case ClassContentField, ClassDataField:
			default:
				return fmt.Errorf("records: field %s.%s has class %q; use content or data", name, fname, f.Class)
			}
			switch f.Type {
			case TypeString, TypeNumber, TypeBoolean:
			default:
				return fmt.Errorf("records: field %s.%s has type %q; use string, number or boolean", name, fname, f.Type)
			}
			if f.Class == ClassContentField && f.Type != TypeString {
				return fmt.Errorf("records: content field %s.%s must be a string", name, fname)
			}
			col.Fields[fname] = f
		}
	}
	return nil
}

// FieldPath names a field for people and for comparison: "collection.field".
type FieldPath string

// ContentFields lists the content fields of the declaration, sorted.
func (r Records) ContentFields() []FieldPath { return r.fieldsOf(ClassContentField) }

// DataFields lists the private fields of the declaration, sorted.
func (r Records) DataFields() []FieldPath { return r.fieldsOf(ClassDataField) }

// fieldsOf lists the fields with the given class, sorted.
func (r Records) fieldsOf(class string) []FieldPath {
	var out []FieldPath
	for cname, col := range r {
		for fname, f := range col.Fields {
			if f.Class == class {
				out = append(out, FieldPath(cname+"."+fname))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Collections lists the collection names, sorted.
func (r Records) Collections() []string {
	out := make([]string, 0, len(r))
	for name := range r {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// JoinFields renders field paths as a comma separated list.
func JoinFields(paths []FieldPath) string {
	s := make([]string, len(paths))
	for i, p := range paths {
		s[i] = string(p)
	}
	return strings.Join(s, ", ")
}

// RecordChanges compares two declarations for an upgrade. Newly searchable
// fields were not content before (private, or not declared), so the agent could
// not see them until now and the user must agree. Dropped fields were content
// and no longer are: their search entries are removed.
func RecordChanges(old, next Records) (newlySearchable, noLongerSearchable []FieldPath) {
	was := map[FieldPath]bool{}
	for _, p := range old.ContentFields() {
		was[p] = true
	}
	now := map[FieldPath]bool{}
	for _, p := range next.ContentFields() {
		now[p] = true
		if !was[p] {
			newlySearchable = append(newlySearchable, p)
		}
	}
	for _, p := range old.ContentFields() {
		if !now[p] {
			noLongerSearchable = append(noLongerSearchable, p)
		}
	}
	return newlySearchable, noLongerSearchable
}
