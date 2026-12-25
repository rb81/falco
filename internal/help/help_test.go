// Tests the bundled help files: the fixed ID list, and that Seed writes every
// file into a skills store within the store's limits, idempotently, without
// touching skills that are not help files.
package help

import (
	"context"
	"database/sql"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"falco/internal/content"
	"falco/internal/skills"
	"falco/internal/storage"
)

// TestIDs checks the exact set of bundled help IDs.
func TestIDs(t *testing.T) {
	want := []string{
		"help/backup",
		"help/help-center",
		"help/style-docx",
		"help/style-pdf",
		"help/style-pptx",
		"help/style-xlsx",
		"help/tools-document-create",
		"help/tools-file-lines",
	}
	got := IDs()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("IDs: got %v, want %v", got, want)
	}
}

// TestSeed checks every bundled file is seeded under its ID with the bundle
// version, is valid bounded UTF-8, and that seeding twice changes nothing.
func TestSeed(t *testing.T) {
	ctx := context.Background()
	store, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// An unrelated plugin skill in the same store must stay untouched.
	if err := store.SeedBundle(ctx, []skills.CoreSkill{{ID: "weather", Version: "1", Text: "plugin skill"}}); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := content.New(db)
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	list, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(IDs())+1 {
		t.Fatalf("listed %d skills, want %d help files plus the plugin skill", len(list), len(IDs()))
	}
	for _, id := range IDs() {
		skill, err := store.Get(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if skill.Core.Version != Version {
			t.Errorf("%s version: %q", id, skill.Core.Version)
		}
		if !strings.HasPrefix(skill.Core.Text, "# ") {
			t.Errorf("%s does not start with a title heading", id)
		}
		if !utf8.ValidString(skill.Core.Text) || len(skill.Core.Text) > skills.MaxCoreBytes ||
			strings.TrimSpace(skill.Core.Text) == "" {
			t.Errorf("%s is not valid bounded UTF-8 text", id)
		}
		if len(skill.Core.Text) > 8<<10 {
			t.Errorf("%s is %d bytes; help files stay a few KiB", id, len(skill.Core.Text))
		}
	}
	if skill, err := store.Get(ctx, "weather"); err != nil || skill.Core.Text != "plugin skill" {
		t.Fatalf("plugin skill changed: %#v %v", skill, err)
	}
	// Every file is also in the content store under the reserved kind, with
	// chunks ready for the embedding queue.
	for _, id := range IDs() {
		found, err := c.Find(ctx, Kind, id)
		if err != nil {
			t.Fatalf("content find %s: %v", id, err)
		}
		info, err := c.Info(ctx, found.ID)
		if err != nil || info.ChunkCount == 0 || info.Item.Kind != Kind || info.Item.Ref != id {
			t.Fatalf("content item %s: %#v %v", id, info, err)
		}
	}
	// Repeated seeding is safe and keeps preferences.
	if err := store.SetPreferences(ctx, IDs()[0], "prefer short answers"); err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	if hits, _ := c.Search(ctx, "style", content.Scope{Everywhere: true}, []string{Kind}, 0, 100); len(hits) == 0 {
		t.Fatal("reseeded help files are not in the content search index")
	}
	skill, err := store.Get(ctx, IDs()[0])
	if err != nil || skill.Preferences != "prefer short answers" {
		t.Fatalf("reseed lost preferences: %#v %v", skill, err)
	}
}

// contentSnap is one help file's stored content footprint: the item id and
// the chunk ids, read straight from the database.
type contentSnap struct {
	itemID int64
	chunks []int64
}

// helpSnapshot maps every help ref to its item id and chunk ids.
func helpSnapshot(t *testing.T, db *sql.DB) map[string]contentSnap {
	t.Helper()
	rows, err := db.Query(`SELECT i.ref, i.id, c.id FROM content_items i
		JOIN content_chunks c ON c.item_id = i.id WHERE i.kind = ? ORDER BY i.ref, c.number`, Kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]contentSnap{}
	for rows.Next() {
		var ref string
		var itemID, chunkID int64
		if err := rows.Scan(&ref, &itemID, &chunkID); err != nil {
			t.Fatal(err)
		}
		s := out[ref]
		s.itemID = itemID
		s.chunks = append(s.chunks, chunkID)
		out[ref] = s
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestSeedContentIdempotent checks that seeding the help bundle into the
// content store is idempotent: an unchanged file keeps its item, its chunk rows
// and their embed states, so nothing is re-queued for embedding, while a
// changed file is replaced and every other file stays untouched.
func TestSeedContentIdempotent(t *testing.T) {
	ctx := context.Background()
	store, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := content.New(db)
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	before := helpSnapshot(t, db)
	if len(before) != len(IDs()) {
		t.Fatalf("seeded %d help refs, want %d", len(before), len(IDs()))
	}
	// The embedding layer finished one chunk.
	var doneChunk int64
	if err := db.QueryRow(`SELECT c.id FROM content_chunks c JOIN content_items i ON i.id = c.item_id
		WHERE i.kind = ? ORDER BY c.id LIMIT 1`, Kind).Scan(&doneChunk); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE content_chunks SET embed_state = 'done' WHERE id = ?`, doneChunk); err != nil {
		t.Fatal(err)
	}
	// Seeding again must not rewrite the stored help content.
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	if after := helpSnapshot(t, db); !reflect.DeepEqual(before, after) {
		t.Fatalf("reseed changed the stored help content:\nbefore %v\nafter  %v", before, after)
	}
	var state string
	if err := db.QueryRow(`SELECT embed_state FROM content_chunks WHERE id = ?`, doneChunk).Scan(&state); err != nil || state != "done" {
		t.Fatalf("reseed reset embed_state of chunk %d: %q, %v", doneChunk, state, err)
	}
	var total, pending int
	if err := db.QueryRow(`SELECT count(*), sum(c.embed_state = 'pending') FROM content_chunks c
		JOIN content_items i ON i.id = c.item_id WHERE i.kind = ?`, Kind).Scan(&total, &pending); err != nil {
		t.Fatal(err)
	}
	if pending != total-1 {
		t.Fatalf("reseed re-queued chunks: %d of %d still pending", pending, total)
	}
	// A changed bundle file is replaced on the next seed while every other
	// file is untouched. The bundle files ship inside the binary, so the
	// change is simulated by writing different text to one ref directly.
	target := IDs()[0]
	if _, err := c.SaveBundled(ctx, content.Item{Kind: Kind, Ref: target, Title: "changed"},
		"changed bundle text, different from the bundled file"); err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	after := helpSnapshot(t, db)
	if after[target].itemID == before[target].itemID {
		t.Fatal("changed help file was not replaced on reseed")
	}
	for _, id := range IDs() {
		if id == target {
			continue
		}
		if after[id].itemID != before[id].itemID || !slices.Equal(after[id].chunks, before[id].chunks) {
			t.Fatalf("reseed touched unchanged help file %s: %+v -> %+v", id, before[id], after[id])
		}
	}
	// The replaced ref holds the bundled text again.
	info, err := c.Find(ctx, Kind, target)
	if err != nil {
		t.Fatal(err)
	}
	var joined strings.Builder
	for start := 1; start <= info.ChunkCount; start += content.MaxPage {
		page, err := c.Read(ctx, info.ID, start, content.MaxPage)
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range page {
			joined.WriteString(ch.Text)
		}
	}
	want, err := fs.ReadFile(files, "files/"+strings.TrimPrefix(target, Prefix)+".md")
	if err != nil {
		t.Fatal(err)
	}
	if joined.String() != string(want) {
		t.Fatal("reseeded help file does not hold the bundled text")
	}
}
