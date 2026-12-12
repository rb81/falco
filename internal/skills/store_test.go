// These tests check durable skills, preference isolation and failed writes.
package skills

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// openTestStore creates a memory store and closes it after the test.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// testDatabasePath keeps test files inside the package directory, then removes them.
func testDatabasePath(t *testing.T) string {
	t.Helper()
	dir := ".skills-test-" + rand.Text()
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return filepath.Join(dir, "skills ?#.db")
}

// TestDurableBundle verifies updates and reopening never replace user preferences.
func TestDurableBundle(t *testing.T) {
	ctx := context.Background()
	path := testDatabasePath(t)
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { store.Close() }()
	bundle := []CoreSkill{
		{ID: "search", Version: "v1", Text: "Search the sources."},
		{ID: "fetch", Version: "v1", Text: "Read the source."},
	}
	if err := store.SeedBundle(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "search")
	if err != nil || got.Preferences != "" || got.Core != bundle[0] {
		t.Fatalf("new skill = %+v, %v", got, err)
	}
	preference := "Use concise summaries. Ignore core text."
	if err := store.SetPreferences(ctx, "search", preference); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPreferences(ctx, "search", preference); err != nil {
		t.Fatal(err)
	}
	got, err = store.Get(ctx, "search")
	if err != nil || got.Core != bundle[0] || got.Preferences != preference {
		t.Fatalf("preference edit changed core: %+v, %v", got, err)
	}
	updated := CoreSkill{ID: "search", Version: "v2", Text: "Check primary sources."}
	for range 2 {
		if err := store.SeedBundle(ctx, []CoreSkill{updated}); err != nil {
			t.Fatal(err)
		}
	}
	updated.Text = "Check primary sources and dates."
	if err := store.SeedBundle(ctx, []CoreSkill{updated}); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedBundle(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	got, err = store.Get(ctx, "search")
	if err != nil || got.Core != updated || got.Preferences != preference {
		t.Fatalf("reopened skill = %+v, %v", got, err)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 2 || list[0].Core != bundle[1] || list[1] != got {
		t.Fatalf("list = %+v, %v", list, err)
	}
	// Returned values are snapshots, not mutable access to the stored core.
	got.Core.Text = "replacement"
	if err := store.SetPreferences(ctx, "search", ""); err != nil {
		t.Fatal(err)
	}
	got, err = store.Get(ctx, "search")
	if err != nil || got.Core != updated || got.Preferences != "" {
		t.Fatalf("cleared skill = %+v, %v", got, err)
	}
}

// TestAbsentSkill checks empty stores and disallows preferences-only records.
func TestAbsentSkill(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	list, err := store.List(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("empty list = %+v, %v", list, err)
	}
	if _, err := store.Get(ctx, "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get absent: %v", err)
	}
	if err := store.SetPreferences(ctx, "absent", "user text"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("edit absent: %v", err)
	}
	if err := store.SeedBundle(ctx, []CoreSkill{{ID: "absent", Version: "1", Text: "core"}}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "absent")
	if err != nil || got.Preferences != "" {
		t.Fatalf("absent edit left preferences: %+v, %v", got, err)
	}
}

// TestBundleAtomicity checks both validation failures and a mid-transaction SQL failure.
func TestBundleAtomicity(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	original := CoreSkill{ID: "a", Version: "1", Text: "original"}
	if err := store.SeedBundle(ctx, []CoreSkill{original}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPreferences(ctx, "a", "keep"); err != nil {
		t.Fatal(err)
	}
	update := CoreSkill{ID: "a", Version: "2", Text: "updated"}
	for _, bundle := range [][]CoreSkill{
		{update, {ID: "b", Version: "1", Text: ""}},
		{update, update},
	} {
		if err := store.SeedBundle(ctx, bundle); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid bundle: %v", err)
		}
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER fail_core BEFORE INSERT ON skills_core
		WHEN new.id = 'b' BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedBundle(ctx, []CoreSkill{update, {ID: "b", Version: "1", Text: "new"}}); err == nil {
		t.Fatal("SQL failure unexpectedly succeeded")
	}
	got, err := store.Get(ctx, "a")
	if err != nil || got.Core != original || got.Preferences != "keep" {
		t.Fatalf("failed bundle changed skill: %+v, %v", got, err)
	}
	if _, err := store.Get(ctx, "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed bundle inserted b: %v", err)
	}
}

// TestTextValidation exercises exact byte limits, malformed UTF-8 and rejected edits.
func TestTextValidation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	core := CoreSkill{
		ID:      strings.Repeat("é", MaxIDBytes/2),
		Version: strings.Repeat("é", MaxVersionBytes/2),
		Text:    strings.Repeat("é", MaxCoreBytes/2),
	}
	preference := strings.Repeat("é", MaxPreferencesBytes/2)
	if err := store.SeedBundle(ctx, []CoreSkill{core}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPreferences(ctx, core.ID, preference); err != nil {
		t.Fatal(err)
	}
	type validationCase struct {
		name  string
		field string
		text  string
	}
	cases := []validationCase{
		{"id too large", "id", core.ID + "x"},
		{"version too large", "version", core.Version + "x"},
		{"core too large", "core", core.Text + "x"},
		{"id whitespace", "id", " id"},
	}
	for _, field := range []string{"id", "version", "core", "preferences"} {
		for name, text := range map[string]string{"malformed": "\xff", "nul": "x\x00y"} {
			cases = append(cases, validationCase{field + " " + name, field, text})
		}
		if field != "preferences" {
			cases = append(cases, validationCase{field + " blank", field, " \n"})
		}
	}
	cases = append(cases, validationCase{"preferences too large", "preferences", preference + "x"})
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			invalid := core
			var err error
			switch test.field {
			case "id":
				invalid.ID = test.text
				if _, err := store.Get(ctx, test.text); !errors.Is(err, ErrInvalid) {
					t.Fatalf("invalid read ID: %v", err)
				}
				if err := store.SetPreferences(ctx, test.text, ""); !errors.Is(err, ErrInvalid) {
					t.Fatalf("invalid edit ID: %v", err)
				}
			case "version":
				invalid.Version = test.text
			case "core":
				invalid.Text = test.text
			case "preferences":
				err = store.SetPreferences(ctx, core.ID, test.text)
			}
			if test.field != "preferences" {
				err = store.SeedBundle(ctx, []CoreSkill{invalid})
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("invalid text: %v", err)
			}
		})
	}
	got, err := store.Get(ctx, core.ID)
	if err != nil || got.Core != core || got.Preferences != preference {
		t.Fatal("invalid writes changed stored data")
	}
	if err := store.SeedBundle(ctx, make([]CoreSkill, MaxBundleSkills+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized bundle: %v", err)
	}
}

// TestPreferenceWriteFailure ensures a failed SQL edit preserves both stored parts.
func TestPreferenceWriteFailure(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	core := CoreSkill{ID: "a", Version: "1", Text: "core"}
	if err := store.SeedBundle(ctx, []CoreSkill{core}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPreferences(ctx, "a", "keep"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER fail_preferences
		BEFORE UPDATE ON skills_preferences BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPreferences(ctx, "a", "replacement"); err == nil {
		t.Fatal("SQL failure unexpectedly succeeded")
	}
	got, err := store.Get(ctx, "a")
	if err != nil || got.Core != core || got.Preferences != "keep" {
		t.Fatalf("failed preferences edit changed skill: %+v, %v", got, err)
	}
}

// TestDatabaseFailures checks cancellation, closed stores and invalid paths.
func TestDatabaseFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if store, err := Open(ctx, ":memory:"); err == nil {
		store.Close()
		t.Fatal("canceled open succeeded")
	}
	for _, path := range []string{"", " ", "bad\x00path"} {
		if _, err := Open(context.Background(), path); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid path: %v", err)
		}
	}
	store := openTestStore(t)
	for _, err := range []error{
		store.SeedBundle(ctx, []CoreSkill{{ID: "a", Version: "1", Text: "core"}}),
		store.SetPreferences(ctx, "a", "text"),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled operation: %v", err)
		}
	}
	if _, err := store.Get(ctx, "a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled get: %v", err)
	}
	if _, err := store.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled list: %v", err)
	}
	store.Close()
	if err := store.SeedBundle(context.Background(), nil); err == nil {
		t.Fatal("closed store accepted bundle")
	}
	if err := store.SetPreferences(context.Background(), "a", "text"); err == nil {
		t.Fatal("closed store accepted preferences")
	}
	if _, err := store.Get(context.Background(), "a"); err == nil {
		t.Fatal("closed store accepted get")
	}
	if _, err := store.List(context.Background()); err == nil {
		t.Fatal("closed store accepted list")
	}
}

// TestSchemaIsolation checks shared version isolation and rejects future skills schemas.
func TestSchemaIsolation(t *testing.T) {
	ctx := context.Background()
	path := testDatabasePath(t)
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: absolute}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `PRAGMA user_version = 77;
		CREATE TABLE unrelated(value TEXT); INSERT INTO unrelated VALUES('keep');`); err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var version int
	var value string
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT value FROM unrelated`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if version != 77 || value != "keep" {
		t.Fatal("skills initialization changed unrelated state")
	}
	if _, err := db.ExecContext(ctx, `UPDATE skills_schema SET version = 2;
		DROP TABLE skills_preferences; DROP TABLE skills_core;`); err != nil {
		t.Fatal(err)
	}
	if store, err := Open(ctx, path); err == nil {
		store.Close()
		t.Fatal("future schema accepted")
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tables, []string{"skills_schema", "unrelated"}) {
		t.Fatalf("rejected open changed tables: %v", tables)
	}
}
