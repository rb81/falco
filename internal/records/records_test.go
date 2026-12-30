// Tests for the plugin record store: isolation between instances and
// workspaces, schema checks, quota, the search copy, and cleanup.
package records

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/pluginmeta"
	"falco/internal/storage"
)

// schema declares one collection with a content field, a data field and a number.
func schema() pluginmeta.Records {
	return pluginmeta.Records{"notes": {Fields: map[string]pluginmeta.RecordField{
		"body":   {Class: pluginmeta.ClassContentField, Type: pluginmeta.TypeString},
		"secret": {Class: pluginmeta.ClassDataField, Type: pluginmeta.TypeString},
		"count":  {Class: pluginmeta.ClassDataField, Type: pluginmeta.TypeNumber},
	}}}
}

// setup opens a migrated database with two plugin instances, a and b.
func setup(t *testing.T) (*Store, *content.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('p', '1', 'channel', CAST(? AS BLOB), 's', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
			approved_digest, created_at, updated_at) VALUES (?, 'p', '1', ?, 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, id, id, digest); err != nil {
			t.Fatal(err)
		}
	}
	return New(db), content.New(db), ctx
}

// bind is a test shortcut for Bind.
func bind(t *testing.T, s *Store, instance, ws string) *Bound {
	t.Helper()
	b, err := s.Bind(instance, ws, schema())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPutGetDeleteList(t *testing.T) {
	s, _, ctx := setup(t)
	b := bind(t, s, "a", "")
	for _, id := range []string{"n2", "n1", "n3"} {
		if err := b.Put(ctx, "notes", id, map[string]any{"body": "hello " + id, "count": 2.0}); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := b.Get(ctx, "notes", "n1")
	if err != nil || !ok || got["body"] != "hello n1" || got["count"] != 2.0 {
		t.Fatalf("get: %v %v %v", got, ok, err)
	}
	list, err := b.List(ctx, "notes", "", 2)
	if err != nil || len(list) != 2 || list[0].ID != "n1" || list[1].ID != "n2" {
		t.Fatalf("list: %v %v", list, err)
	}
	if list, _ = b.List(ctx, "notes", "n2", 10); len(list) != 1 || list[0].ID != "n3" {
		t.Fatalf("after cursor: %v", list)
	}
	if ok, err := b.Delete(ctx, "notes", "n1"); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if ok, _ := b.Delete(ctx, "notes", "n1"); ok {
		t.Fatal("second delete reported a record")
	}
	if _, ok, _ := b.Get(ctx, "notes", "n1"); ok {
		t.Fatal("deleted record still there")
	}
	// A put replaces the record; a nil value clears a field.
	if err := b.Put(ctx, "notes", "n2", map[string]any{"count": 1.0}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = b.Get(ctx, "notes", "n2")
	if _, has := got["body"]; has || got["count"] != 1.0 {
		t.Fatalf("replace kept old fields: %v", got)
	}
}

func TestInstancesAreIsolated(t *testing.T) {
	s, _, ctx := setup(t)
	a, b := bind(t, s, "a", ""), bind(t, s, "b", "")
	if err := a.Put(ctx, "notes", "x", map[string]any{"body": "from a"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := b.Get(ctx, "notes", "x"); ok {
		t.Fatal("instance b read a's record")
	}
	if list, _ := b.List(ctx, "notes", "", 10); len(list) != 0 {
		t.Fatalf("instance b listed a's records: %v", list)
	}
	if ok, _ := b.Delete(ctx, "notes", "x"); ok {
		t.Fatal("instance b deleted a's record")
	}
	if _, ok, _ := a.Get(ctx, "notes", "x"); !ok {
		t.Fatal("a lost its record")
	}
}

func TestWorkspaceScope(t *testing.T) {
	s, _, ctx := setup(t)
	global, w1, w2 := bind(t, s, "a", ""), bind(t, s, "a", "w1"), bind(t, s, "a", "w2")
	for _, c := range []struct {
		b    *Bound
		body string
	}{{global, "g"}, {w1, "one"}, {w2, "two"}} {
		if err := c.b.Put(ctx, "notes", "same", map[string]any{"body": c.body}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		b    *Bound
		want string
	}{{global, "g"}, {w1, "one"}, {w2, "two"}} {
		got, ok, _ := c.b.Get(ctx, "notes", "same")
		if !ok || got["body"] != c.want {
			t.Fatalf("want %q got %v", c.want, got)
		}
		if list, _ := c.b.List(ctx, "notes", "", 10); len(list) != 1 {
			t.Fatalf("list crossed workspaces: %v", list)
		}
	}
	if err := PurgeWorkspaceTxForTest(ctx, s, "w1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w1.Get(ctx, "notes", "same"); ok {
		t.Fatal("workspace purge kept its record")
	}
	if _, ok, _ := w2.Get(ctx, "notes", "same"); !ok {
		t.Fatal("workspace purge removed another workspace's record")
	}
}

// PurgeWorkspaceTxForTest runs PurgeWorkspaceTx in its own transaction.
func PurgeWorkspaceTxForTest(ctx context.Context, s *Store, ws string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := PurgeWorkspaceTx(ctx, tx, ws); err != nil {
		return err
	}
	return tx.Commit()
}

func TestSchemaIsEnforced(t *testing.T) {
	s, _, ctx := setup(t)
	b := bind(t, s, "a", "")
	secret := "SENSITIVE-VALUE-123"
	for name, c := range map[string]struct {
		coll, id string
		fields   map[string]any
	}{
		"collection": {"other", "x", map[string]any{"body": "t"}},
		"field":      {"notes", "x", map[string]any{"nope": secret}},
		"type":       {"notes", "x", map[string]any{"count": secret}},
		"number":     {"notes", "x", map[string]any{"body": 5.0}},
		"object":     {"notes", "x", map[string]any{"body": map[string]any{"k": secret}}},
		"id slash":   {"notes", "a/b", map[string]any{"body": "t"}},
		"id empty":   {"notes", "", map[string]any{"body": "t"}},
		"field size": {"notes", "x", map[string]any{"body": strings.Repeat("x", pluginmeta.MaxRecordFieldBytes+1)}},
		"record size": {"notes", "x", map[string]any{"body": strings.Repeat("x", pluginmeta.MaxRecordFieldBytes),
			"secret": strings.Repeat("y", pluginmeta.MaxRecordFieldBytes), "count": 1.0}},
	} {
		err := b.Put(ctx, c.coll, c.id, c.fields)
		if name == "record size" {
			// Fields are within their own bound; the sum is 128 KiB, under the record bound.
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			continue
		}
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: error leaks a value: %v", name, err)
		}
	}
	if _, _, err := b.Get(ctx, "other", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("get undeclared: %v", err)
	}
	empty, _ := s.Bind("a", "", nil)
	if err := empty.Put(ctx, "notes", "x", map[string]any{"body": "t"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no schema: %v", err)
	}
	if _, err := s.Bind("a/b", "", schema()); err == nil {
		t.Fatal("bind accepted an instance id with a slash")
	}
}

func TestQuota(t *testing.T) {
	s, _, ctx := setup(t)
	s.Quota = 2000
	b := bind(t, s, "a", "")
	other := bind(t, s, "b", "")
	if err := b.Put(ctx, "notes", "big", map[string]any{"body": strings.Repeat("x", 600)}); err != nil {
		t.Fatal(err)
	}
	// Row copy plus search copy count, so a 600 byte body costs about 1200.
	u, _ := s.Usage(ctx, "a")
	if u.Records != 1 || u.Index != 600 || u.Total() < 1200 || u.Quota != 2000 {
		t.Fatalf("usage: %+v", u)
	}
	err := b.Put(ctx, "notes", "more", map[string]any{"body": strings.Repeat("y", 600)})
	if !errors.Is(err, ErrQuota) {
		t.Fatalf("want quota error, got %v", err)
	}
	if _, ok, _ := b.Get(ctx, "notes", "more"); ok {
		t.Fatal("failed put left a record")
	}
	if after, _ := s.Usage(ctx, "a"); after.Total() != u.Total() {
		t.Fatalf("failed put changed usage: %+v", after)
	}
	// Another instance has its own quota.
	if err := other.Put(ctx, "notes", "x", map[string]any{"body": strings.Repeat("z", 600)}); err != nil {
		t.Fatalf("other instance: %v", err)
	}
	// A put that shrinks usage is allowed even when over the limit.
	s.Quota = 100
	if err := b.Put(ctx, "notes", "big", map[string]any{"body": "small"}); err != nil {
		t.Fatalf("shrinking put: %v", err)
	}
	if ok, err := b.Delete(ctx, "notes", "big"); err != nil || !ok {
		t.Fatal("delete over quota must work")
	}
}

func TestContentIndexAndDataNeverLeak(t *testing.T) {
	s, c, ctx := setup(t)
	b := bind(t, s, "a", "w1")
	if err := b.Put(ctx, "notes", "n1", map[string]any{"body": "the quokka plan", "secret": "hidden-walrus", "count": 7.0}); err != nil {
		t.Fatal(err)
	}
	hits, err := c.Search(ctx, "quokka", content.Scope{Workspace: "w1", RefPrefixes: []string{RefPrefix("a")}}, []string{Kind}, 0, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("content search: %v %v", hits, err)
	}
	ref, ok := ParseRef(hits[0].Item.Ref)
	if !ok || ref != (Ref{Instance: "a", Collection: "notes", ID: "n1", Field: "body"}) {
		t.Fatalf("ref: %+v", ref)
	}
	if hits, _ := c.Search(ctx, "hidden-walrus", content.Scope{Everywhere: true}, nil, 0, 10); len(hits) != 0 {
		t.Fatalf("data field is searchable: %v", hits)
	}
	// No content row or chunk anywhere may hold a data value.
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_chunks WHERE text LIKE '%walrus%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("data value in chunks: %d %v", n, err)
	}
	// Scope: a chat in another workspace, or none, does not see it.
	for _, scope := range []content.Scope{{Workspace: "w2"}, {}, {Workspace: "w2", RefPrefixes: []string{RefPrefix("b")}}} {
		if hits, _ := c.Search(ctx, "quokka", scope, nil, 0, 10); len(hits) != 0 {
			t.Fatalf("scope %+v saw the record", scope)
		}
	}
	// Re-put with a changed body replaces the index; delete removes it.
	if err := b.Put(ctx, "notes", "n1", map[string]any{"body": "an axolotl note"}); err != nil {
		t.Fatal(err)
	}
	if hits, _ := c.Search(ctx, "quokka", content.Scope{Everywhere: true}, nil, 0, 10); len(hits) != 0 {
		t.Fatal("old text still indexed")
	}
	if _, err := b.Delete(ctx, "notes", "n1"); err != nil {
		t.Fatal(err)
	}
	if hits, _ := c.Search(ctx, "axolotl", content.Scope{Everywhere: true}, nil, 0, 10); len(hits) != 0 {
		t.Fatal("deleted record still indexed")
	}
}

func TestClearAndUninstallPurge(t *testing.T) {
	s, c, ctx := setup(t)
	for _, id := range []string{"a", "b"} {
		if err := bind(t, s, id, "").Put(ctx, "notes", "n", map[string]any{"body": "needle"}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Clear(ctx, "a"); err != nil || n != 1 {
		t.Fatalf("clear: %d %v", n, err)
	}
	hits, _ := c.Search(ctx, "needle", content.Scope{Everywhere: true}, nil, 0, 10)
	if len(hits) != 1 || !strings.HasPrefix(hits[0].Item.Ref, "b/") {
		t.Fatalf("clear touched the wrong instance: %v", hits)
	}
	// Deleting the instance row cascades to its records.
	if _, err := s.db.Exec(`DELETE FROM plugin_instances WHERE id = 'b'`); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM plugin_records`).Scan(&n)
	if n != 0 {
		t.Fatalf("instance delete left %d records", n)
	}
}

func TestReconcileOnUpgrade(t *testing.T) {
	s, c, ctx := setup(t)
	old := schema()
	b := bind(t, s, "a", "")
	if err := b.Put(ctx, "notes", "n1", map[string]any{"body": "findable text", "secret": "s", "count": 3.0}); err != nil {
		t.Fatal(err)
	}
	reconcile := func(next pluginmeta.Records) {
		t.Helper()
		tx, _ := s.db.BeginTx(ctx, nil)
		defer tx.Rollback()
		if err := ReconcileTx(ctx, tx, "a", old, next); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		old = next
	}
	search := func(q string) int {
		hits, _ := c.Search(ctx, q, content.Scope{Everywhere: true}, nil, 0, 10)
		return len(hits)
	}
	// content -> data purges the chunks but keeps the value for the plugin.
	next := schema()
	next["notes"].Fields["body"] = pluginmeta.RecordField{Class: pluginmeta.ClassDataField, Type: pluginmeta.TypeString}
	reconcile(next)
	if search("findable") != 0 {
		t.Fatal("content->data left chunks")
	}
	if got, _, _ := bind(t, s, "a", "").Get(ctx, "notes", "n1"); got["body"] != "findable text" {
		t.Fatalf("value lost: %v", got)
	}
	// data -> content indexes it.
	next = schema()
	reconcile(next)
	if search("findable") != 1 {
		t.Fatal("data->content did not index")
	}
	// Removing and retyping fields drops their values.
	next = pluginmeta.Records{"notes": {Fields: map[string]pluginmeta.RecordField{
		"body":  {Class: pluginmeta.ClassContentField, Type: pluginmeta.TypeString},
		"count": {Class: pluginmeta.ClassDataField, Type: pluginmeta.TypeString},
	}}}
	reconcile(next)
	got, _, _ := mustBind(t, s, next).Get(ctx, "notes", "n1")
	if _, has := got["secret"]; has || got["count"] != nil || got["body"] != "findable text" {
		t.Fatalf("after retype: %v", got)
	}
	// Removing the collection removes the records and the index.
	reconcile(pluginmeta.Records{})
	if search("findable") != 0 {
		t.Fatal("collection removal left chunks")
	}
	if u, _ := s.Usage(ctx, "a"); u.Total() != 0 || u.Records != 0 {
		t.Fatalf("usage after removal: %+v", u)
	}
}

// mustBind binds instance a with a given schema.
func mustBind(t *testing.T, s *Store, schema pluginmeta.Records) *Bound {
	t.Helper()
	b, err := s.Bind("a", "", schema)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestReconcileKeepsEmptiedRecord checks that a record whose fields are all
// dropped by a schema change keeps its row and id (the docs promise fields
// are cleared, not records deleted), while a removed collection still deletes
// its records.
func TestReconcileKeepsEmptiedRecord(t *testing.T) {
	s, _, ctx := setup(t)
	old := schema()
	b := bind(t, s, "a", "")
	if err := b.Put(ctx, "notes", "n1", map[string]any{"body": "text", "count": 3.0}); err != nil {
		t.Fatal(err)
	}
	// A schema whose notes collection declares no fields at all: every field
	// of the record is dropped.
	next := pluginmeta.Records{"notes": {Fields: map[string]pluginmeta.RecordField{}}}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ReconcileTx(ctx, tx, "a", old, next); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, found, err := bind(t, s, "a", "").Get(ctx, "notes", "n1")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("record with all fields dropped was deleted")
	}
	if len(got) != 0 {
		t.Fatalf("dropped fields survived: %v", got)
	}
	// Removing the collection still deletes the record.
	tx, err = s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ReconcileTx(ctx, tx, "a", next, pluginmeta.Records{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := bind(t, s, "a", "").Get(ctx, "notes", "n1"); found {
		t.Fatal("removed collection left its record")
	}
}
