// Package records is the plugin record store. A plugin keeps small structured
// records in collections it declared in its manifest. Each field is either
// "data" (kept for the plugin only) or "content" (also indexed so the agent can
// search it). A Bound store serves one plugin instance and storage namespace;
// runtime calls use the shared namespace.
//
// Rules this package enforces, in the order a plugin meets them:
//   - only declared collections and fields, with the declared types;
//   - bounded sizes (see pluginmeta) and a per-instance quota;
//   - data fields are stored only in the record row. They are never chunked,
//     embedded, searched or put in an error message;
//   - error messages carry names, never values.
package records

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"falco/internal/content"
	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
)

// Kind is the content kind under which content fields are indexed.
const Kind = "record"

// DefaultQuota is the most one plugin instance may store: record rows, their
// indexed chunks and their vectors together.
const DefaultQuota int64 = 100 << 20

const (
	maxIDBytes    = 256
	defaultLimit  = 50
	maxLimit      = 100
	maxListBytes  = 512 << 10
	maxNameInText = 64
)

// The errors a plugin or the settings page can see. Their text is safe to show
// to the plugin: it holds no record values.
var (
	ErrInvalid  = errors.New("records: invalid request")
	ErrQuota    = errors.New("records: plugin data quota exceeded")
	ErrInternal = errors.New("records: storage error")
)

// Store holds the database and the quota. Quota is read at every put, so a
// test or a setting may change it.
type Store struct {
	db    *sql.DB
	Quota int64
}

// New returns a store with the default quota.
func New(db *sql.DB) *Store { return &Store{db: db, Quota: DefaultQuota} }

// Bound is one instance's record namespace and satisfies pluginrt.RecordStore.
// Runtime calls always use the shared empty-workspace namespace.
type Bound struct {
	s         *Store
	instance  string
	workspace string
	schema    pluginmeta.Records
}

var _ pluginrt.RecordStore = (*Bound)(nil)

// ValidInstanceID reports whether id can name an instance: non-empty, at most
// 128 bytes, valid UTF-8, and free of the characters that break storage keys —
// the slash that separates an instance from the rest of a content ref, and the
// whitespace and NUL the plugin store refuses. The plugin store uses this rule
// when it creates an instance and records.Bind when it binds one, so an
// instance can never exist that the other side refuses.
func ValidInstanceID(id string) bool {
	return id != "" && len(id) <= 128 && utf8.ValidString(id) &&
		!strings.ContainsAny(id, "/ \t\r\n\x00")
}

// Bind returns the store for one instance and storage namespace. Runtime calls
// use the empty workspace. The schema is the one the instance's manifest
// declares; a plugin that declares nothing can store nothing.
func (s *Store) Bind(instance, workspace string, schema pluginmeta.Records) (*Bound, error) {
	if !ValidInstanceID(instance) || len(workspace) > 128 || !utf8.ValidString(workspace) {
		return nil, ErrInvalid
	}
	return &Bound{s: s, instance: instance, workspace: workspace, schema: schema}, nil
}

// dbtx is what both *sql.DB and *sql.Tx offer, so helpers serve either.
type dbtx interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// RefPrefix is the start of every content ref the instance owns. Searches use
// it to stay inside one instance.
func RefPrefix(instance string) string { return instance + "/" }

// refRange turns a prefix into a [from, to) range the index can serve.
func refRange(instance string) (string, string) {
	p := RefPrefix(instance)
	return p, p[:len(p)-1] + "0"
}

// workspaceKey names a workspace inside a content ref ("g" means global).
func workspaceKey(workspace string) string {
	if workspace == "" {
		return "g"
	}
	return "w:" + url.PathEscape(workspace)
}

// contentRef builds the content ref of one indexed field.
func contentRef(instance, collection, workspace, id, field string) string {
	return instance + "/" + collection + "/" + workspaceKey(workspace) + "/" + url.PathEscape(id) + "/" + field
}

// Ref says where an indexed field came from.
type Ref struct{ Instance, Collection, ID, Field string }

// ParseRef splits a content ref back into its parts. The second result is
// false for anything that is not a record ref.
func ParseRef(ref string) (Ref, bool) {
	parts := strings.Split(ref, "/")
	if len(parts) != 5 {
		return Ref{}, false
	}
	id, err := url.PathUnescape(parts[3])
	if err != nil {
		return Ref{}, false
	}
	return Ref{Instance: parts[0], Collection: parts[1], ID: id, Field: parts[4]}, true
}

// short keeps a plugin-supplied name from filling an error message.
func short(s string) string {
	if len(s) > maxNameInText {
		s = s[:maxNameInText]
	}
	return strings.ToValidUTF8(s, "?")
}

// validID accepts a record id: UTF-8, no slash and no control characters.
func validID(id string) bool {
	if id == "" || len(id) > maxIDBytes || !utf8.ValidString(id) || strings.Contains(id, "/") {
		return false
	}
	return !strings.ContainsFunc(id, unicode.IsControl)
}

// check validates a record against the schema and returns the cleaned fields
// (nil values dropped) and their JSON form. Messages name fields, never values.
func (b *Bound) check(collection, id string, fields map[string]any) (map[string]any, []byte, error) {
	coll, ok := b.schema[collection]
	if !ok {
		return nil, nil, fmt.Errorf("%w: undeclared collection %q", ErrInvalid, short(collection))
	}
	if !validID(id) {
		return nil, nil, fmt.Errorf("%w: bad record id", ErrInvalid)
	}
	clean := make(map[string]any, len(fields))
	for name, v := range fields {
		def, ok := coll.Fields[name]
		if !ok {
			return nil, nil, fmt.Errorf("%w: undeclared field %q", ErrInvalid, short(name))
		}
		switch x := v.(type) {
		case nil:
			continue
		case string:
			if def.Type != pluginmeta.TypeString || len(x) > pluginmeta.MaxRecordFieldBytes || !utf8.ValidString(x) {
				return nil, nil, fmt.Errorf("%w: bad value for field %q", ErrInvalid, name)
			}
		case float64:
			if def.Type != pluginmeta.TypeNumber || math.IsNaN(x) || math.IsInf(x, 0) {
				return nil, nil, fmt.Errorf("%w: bad value for field %q", ErrInvalid, name)
			}
		case bool:
			if def.Type != pluginmeta.TypeBoolean {
				return nil, nil, fmt.Errorf("%w: bad value for field %q", ErrInvalid, name)
			}
		default:
			return nil, nil, fmt.Errorf("%w: bad value for field %q", ErrInvalid, name)
		}
		clean[name] = v
	}
	raw, err := json.Marshal(clean)
	if err != nil || len(raw) > pluginmeta.MaxRecordBytes {
		return nil, nil, fmt.Errorf("%w: record too large", ErrInvalid)
	}
	return clean, raw, nil
}

// wsArg is the workspace as a SQL value: NULL for none.
func wsArg(workspace string) any {
	if workspace == "" {
		return nil
	}
	return workspace
}

// Put creates or replaces a record. Content fields are re-indexed in the same
// transaction, so the row and its search copy never disagree. A put that would
// push the instance over its quota fails and changes nothing, unless it makes
// the instance's usage smaller.
func (b *Bound) Put(ctx context.Context, collection, id string, fields map[string]any) error {
	clean, raw, err := b.check(collection, id, fields)
	if err != nil {
		return err
	}
	tx, err := b.s.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrInternal
	}
	defer tx.Rollback()
	before, err := usageTx(ctx, tx, b.instance)
	if err != nil {
		return ErrInternal
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_records(instance_id, collection, id, workspace_id, data, bytes, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance_id, collection, id, ifnull(workspace_id, '')) DO UPDATE
		SET data = excluded.data, bytes = excluded.bytes, updated_at = excluded.updated_at`,
		b.instance, collection, id, wsArg(b.workspace), string(raw), len(raw)+len(collection)+len(id), now); err != nil {
		return ErrInternal
	}
	if err := indexTx(ctx, tx, b.instance, collection, b.workspace, id, b.schema[collection], clean); err != nil {
		return ErrInternal
	}
	after, err := usageTx(ctx, tx, b.instance)
	if err != nil {
		return ErrInternal
	}
	if limit := b.s.Quota; after.Total() > limit && after.Total() > before.Total() {
		return ErrQuota
	}
	if err := tx.Commit(); err != nil {
		return ErrInternal
	}
	return nil
}

// indexTx replaces the search copy of one record: it removes every indexed
// field of the record and saves the non-empty content fields. Data fields are
// never passed to the content store.
func indexTx(ctx context.Context, tx *sql.Tx, instance, collection, workspace, id string, coll pluginmeta.Collection, fields map[string]any) error {
	if err := unindexTx(ctx, tx, instance, collection, workspace, id); err != nil {
		return err
	}
	for name, def := range coll.Fields {
		if def.Class != pluginmeta.ClassContentField {
			continue
		}
		text, _ := fields[name].(string)
		if strings.TrimSpace(text) == "" {
			continue
		}
		item := content.Item{Kind: Kind, Ref: contentRef(instance, collection, workspace, id, name), Workspace: workspace, Title: collection + "." + name}
		if _, err := content.SaveTx(ctx, tx, item, text, content.Options{}); err != nil {
			return err
		}
	}
	return nil
}

// unindexTx removes the indexed fields of one record.
func unindexTx(ctx context.Context, tx dbtx, instance, collection, workspace, id string) error {
	base := instance + "/" + collection + "/" + workspaceKey(workspace) + "/" + url.PathEscape(id) + "/"
	_, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref >= ? AND ref < ?`,
		Kind, base, base[:len(base)-1]+"0")
	return err
}

// Get returns one record, or false when there is none in this workspace.
func (b *Bound) Get(ctx context.Context, collection, id string) (map[string]any, bool, error) {
	if _, ok := b.schema[collection]; !ok {
		return nil, false, fmt.Errorf("%w: undeclared collection %q", ErrInvalid, short(collection))
	}
	if !validID(id) {
		return nil, false, fmt.Errorf("%w: bad record id", ErrInvalid)
	}
	var data string
	err := b.s.db.QueryRowContext(ctx, `SELECT data FROM plugin_records
		WHERE instance_id = ? AND collection = ? AND id = ? AND ifnull(workspace_id, '') = ?`,
		b.instance, collection, id, b.workspace).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, ErrInternal
	}
	var out map[string]any
	if json.Unmarshal([]byte(data), &out) != nil {
		return nil, false, ErrInternal
	}
	return out, true, nil
}

// Delete removes a record and its search copy. It reports whether one existed.
func (b *Bound) Delete(ctx context.Context, collection, id string) (bool, error) {
	if _, ok := b.schema[collection]; !ok {
		return false, fmt.Errorf("%w: undeclared collection %q", ErrInvalid, short(collection))
	}
	if !validID(id) {
		return false, fmt.Errorf("%w: bad record id", ErrInvalid)
	}
	tx, err := b.s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, ErrInternal
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM plugin_records
		WHERE instance_id = ? AND collection = ? AND id = ? AND ifnull(workspace_id, '') = ?`,
		b.instance, collection, id, b.workspace)
	if err != nil {
		return false, ErrInternal
	}
	n, _ := res.RowsAffected()
	if err := unindexTx(ctx, tx, b.instance, collection, b.workspace, id); err != nil {
		return false, ErrInternal
	}
	if err := tx.Commit(); err != nil {
		return false, ErrInternal
	}
	return n > 0, nil
}

// List returns records of one collection in id order, starting after the given
// id. The page is at most 100 records and about 512 KiB; the plugin pages on.
func (b *Bound) List(ctx context.Context, collection, after string, limit int) ([]pluginrt.RecordEntry, error) {
	if _, ok := b.schema[collection]; !ok {
		return nil, fmt.Errorf("%w: undeclared collection %q", ErrInvalid, short(collection))
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if len(after) > maxIDBytes || !utf8.ValidString(after) {
		return nil, fmt.Errorf("%w: bad cursor", ErrInvalid)
	}
	rows, err := b.s.db.QueryContext(ctx, `SELECT id, data FROM plugin_records
		WHERE instance_id = ? AND collection = ? AND ifnull(workspace_id, '') = ? AND id > ?
		ORDER BY id LIMIT ?`, b.instance, collection, b.workspace, after, limit)
	if err != nil {
		return nil, ErrInternal
	}
	defer rows.Close()
	var out []pluginrt.RecordEntry
	size := 0
	for rows.Next() {
		var id, data string
		if rows.Scan(&id, &data) != nil {
			return nil, ErrInternal
		}
		size += len(data) + len(id)
		if size > maxListBytes && len(out) > 0 {
			break
		}
		var fields map[string]any
		if json.Unmarshal([]byte(data), &fields) != nil {
			return nil, ErrInternal
		}
		out = append(out, pluginrt.RecordEntry{ID: id, Fields: fields})
	}
	if rows.Err() != nil {
		return nil, ErrInternal
	}
	return out, nil
}

// Usage is what one instance stores, split by where the bytes live.
type Usage struct {
	Records int   // number of records
	Rows    int64 // bytes in record rows
	Index   int64 // bytes of indexed content text
	Vectors int64 // bytes of embedding vectors
	Quota   int64
}

// Total is every byte counted against the quota.
func (u Usage) Total() int64 { return u.Rows + u.Index + u.Vectors }

// usageTx measures one instance inside a transaction or on the database.
func usageTx(ctx context.Context, q dbtx, instance string) (Usage, error) {
	from, to := refRange(instance)
	var u Usage
	if err := q.QueryRowContext(ctx, `SELECT count(*), COALESCE(SUM(bytes), 0) FROM plugin_records WHERE instance_id = ?`, instance).Scan(&u.Records, &u.Rows); err != nil {
		return u, err
	}
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(bytes), 0) FROM content_items WHERE kind = ? AND ref >= ? AND ref < ?`, Kind, from, to).Scan(&u.Index); err != nil {
		return u, err
	}
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(length(v.vec)), 0) FROM content_items i
		JOIN content_chunks c ON c.item_id = i.id JOIN content_vectors v ON v.chunk_id = c.id
		WHERE i.kind = ? AND i.ref >= ? AND i.ref < ?`, Kind, from, to).Scan(&u.Vectors)
	return u, err
}

// Usage reports what an instance stores and the quota it is measured against.
func (s *Store) Usage(ctx context.Context, instance string) (Usage, error) {
	u, err := usageTx(ctx, s.db, instance)
	if err != nil {
		return Usage{}, fmt.Errorf("measure plugin records: %w", err)
	}
	u.Quota = s.Quota
	return u, nil
}

// Clear deletes every record of an instance across all workspaces, with the
// search copies, and reports how many records were removed.
func (s *Store) Clear(ctx context.Context, instance string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("clear plugin records: %w", err)
	}
	defer tx.Rollback()
	n, err := PurgeTx(ctx, tx, instance)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("clear plugin records: %w", err)
	}
	return n, nil
}

// PurgeTx deletes an instance's records and search copies inside a transaction
// the caller owns. Plugin removal calls it so nothing is left behind.
func PurgeTx(ctx context.Context, tx dbtx, instance string) (int, error) {
	from, to := refRange(instance)
	res, err := tx.ExecContext(ctx, `DELETE FROM plugin_records WHERE instance_id = ?`, instance)
	if err != nil {
		return 0, fmt.Errorf("purge plugin records: %w", err)
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref >= ? AND ref < ?`, Kind, from, to); err != nil {
		return 0, fmt.Errorf("purge plugin records: %w", err)
	}
	return int(n), nil
}

// PurgeWorkspaceTx deletes every record made in a workspace, for all
// instances, with their search copies. Normal workspace deletion preserves
// records and does not call this legacy cleanup helper.
func PurgeWorkspaceTx(ctx context.Context, tx dbtx, workspace string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_records WHERE workspace_id = ?`, workspace); err != nil {
		return fmt.Errorf("purge workspace records: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND workspace = ?`, Kind, workspace); err != nil {
		return fmt.Errorf("purge workspace records: %w", err)
	}
	return nil
}

// ReconcileTx brings stored records in line with a new schema when a plugin is
// upgraded. Records of removed collections go; removed fields and fields whose
// type changed are dropped, but the record row itself stays even when no field
// survives, so its id keeps resolving; the search copy is rebuilt from what
// remains. So a field that turns from content to data loses its chunks and
// vectors, and a field that turns from data to content is indexed only now,
// which is why the upgrade review asks the user first.
func ReconcileTx(ctx context.Context, tx *sql.Tx, instance string, old, next pluginmeta.Records) error {
	oldChanges, newChanges := pluginmeta.RecordChanges(old, next)
	if len(oldChanges) == 0 && len(newChanges) == 0 && sameShape(old, next) {
		return nil
	}
	type row struct {
		collection, id, workspace, data string
	}
	rows, err := tx.QueryContext(ctx, `SELECT collection, id, ifnull(workspace_id, ''), data FROM plugin_records WHERE instance_id = ?`, instance)
	if err != nil {
		return fmt.Errorf("reconcile plugin records: %w", err)
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.collection, &r.id, &r.workspace, &r.data); err != nil {
			rows.Close()
			return fmt.Errorf("reconcile plugin records: %w", err)
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reconcile plugin records: %w", err)
	}
	from, to := refRange(instance)
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref >= ? AND ref < ?`, Kind, from, to); err != nil {
		return fmt.Errorf("reconcile plugin records: %w", err)
	}
	for _, r := range all {
		coll, ok := next[r.collection]
		var fields map[string]any
		if ok && json.Unmarshal([]byte(r.data), &fields) != nil {
			ok = false
		}
		kept := map[string]any{}
		for name, v := range fields {
			if def, found := coll.Fields[name]; found && typeMatches(def.Type, v) {
				kept[name] = v
			}
		}
		if !ok {
			// The collection is gone (or the stored data no longer parses):
			// the row goes with it.
			if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_records WHERE instance_id = ? AND collection = ? AND id = ? AND ifnull(workspace_id, '') = ?`,
				instance, r.collection, r.id, r.workspace); err != nil {
				return fmt.Errorf("reconcile plugin records: %w", err)
			}
			continue
		}
		// Fields the new schema dropped are cleared, but the record itself
		// stays — even when no field survives — so its id keeps resolving and
		// a later schema that re-adds a field finds the record again.
		raw, _ := json.Marshal(kept)
		if _, err := tx.ExecContext(ctx, `UPDATE plugin_records SET data = ?, bytes = ?
			WHERE instance_id = ? AND collection = ? AND id = ? AND ifnull(workspace_id, '') = ?`,
			string(raw), len(raw)+len(r.collection)+len(r.id), instance, r.collection, r.id, r.workspace); err != nil {
			return fmt.Errorf("reconcile plugin records: %w", err)
		}
		if err := indexTx(ctx, tx, instance, r.collection, r.workspace, r.id, coll, kept); err != nil {
			return fmt.Errorf("reconcile plugin records: %w", err)
		}
	}
	return nil
}

// sameShape reports whether two schemas declare the same fields with the same
// types and classes.
func sameShape(a, b pluginmeta.Records) bool {
	if len(a) != len(b) {
		return false
	}
	for name, ca := range a {
		cb, ok := b[name]
		if !ok || len(ca.Fields) != len(cb.Fields) {
			return false
		}
		for f, fa := range ca.Fields {
			if fb, ok := cb.Fields[f]; !ok || fa != fb {
				return false
			}
		}
	}
	return true
}

// typeMatches reports whether a stored JSON value fits a declared type.
func typeMatches(typ string, v any) bool {
	switch v.(type) {
	case string:
		return typ == pluginmeta.TypeString
	case float64:
		return typ == pluginmeta.TypeNumber
	case bool:
		return typ == pluginmeta.TypeBoolean
	}
	return false
}

// workspaceKeyType keeps the context key private to this package.
type workspaceKeyType struct{}

// WithWorkspace returns a context that carries the workspace of the calling
// conversation for callers that need it. Plugin runtime records ignore it and
// always use the shared instance namespace.
func WithWorkspace(ctx context.Context, workspace string) context.Context {
	return context.WithValue(ctx, workspaceKeyType{}, workspace)
}

// WorkspaceFrom returns the workspace set by WithWorkspace, or "".
func WorkspaceFrom(ctx context.Context) string {
	w, _ := ctx.Value(workspaceKeyType{}).(string)
	return w
}
