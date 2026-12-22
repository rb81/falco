// Tests for the worker file-tools adapter: creation through the shared flow,
// line reads and edits gated to handed or self-created files, and the
// owner-approval flow on files the worker did not add.
package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/help"
	"falco/internal/library"
	"falco/internal/runner"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/workers"
)

// TestWorkerFileToolsAdapter exercises the adapter against real stores.
func TestWorkerFileToolsAdapter(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "falco.db")
	db, err := storage.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(db)
	ws, err := workers.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	sk, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := help.Seed(ctx, sk, content.New(db)); err != nil {
		t.Fatal(err)
	}
	// A co-resident plugin skill must never leak through the help tools.
	if err := sk.SeedBundle(ctx, []skills.CoreSkill{{ID: "caldav", Version: "1", Text: "calendar rules"}}); err != nil {
		t.Fatal(err)
	}
	ft := &workerFileTools{library: lib, workers: ws, skills: sk, content: content.New(db), created: map[string]map[string]bool{}}

	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 8, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}

	// document_create saves through the shared flow and remembers the file.
	out, err := ft.Call(ctx, w.ID, runner.DocumentCreateTool,
		[]byte(`{"kind":"narrative","narrative":{"format":"markdown","content":"| A |\n| --- |\n| x |\n"},"output":"csv","title":"wreport"}`))
	if err != nil || !strings.Contains(out, "wreport.csv") {
		t.Fatalf("create: %q %v", out, err)
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	var id string
	for _, file := range files {
		if file.Name == "wreport.csv" {
			id = file.ID
			if file.Author != library.AuthorAgent {
				t.Fatalf("created file author: %s", file.Author)
			}
		}
	}
	if id == "" {
		t.Fatal("no wreport.csv in the Library")
	}

	// The worker reads back a file it created, by lines.
	out, err = ft.Call(ctx, w.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`"}`))
	if err != nil || !strings.Contains(out, "x") || !strings.Contains(out, "Lines 1 to") {
		t.Fatalf("read own file: %q %v", out, err)
	}

	// The worker edits its own file by targeted lines.
	out, err = ft.Call(ctx, w.ID, runner.EditFileLinesTool,
		[]byte(`{"file_id":"`+id+`","edits":[{"line":2,"text":"y"}]}`))
	if err != nil || !strings.Contains(out, "Edited") {
		t.Fatalf("edit own file: %q %v", out, err)
	}
	_, data, err := lib.Original(ctx, id)
	if err != nil || string(data) != "A\ny\n" {
		t.Fatalf("original after edit: %q %v", data, err)
	}

	// Another worker cannot read or edit it.
	w2, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ft.Call(ctx, w2.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`"}`)); err == nil {
		t.Fatal("foreign worker read the file")
	}
	if _, err := ft.Call(ctx, w2.ID, runner.EditFileLinesTool, []byte(`{"file_id":"`+id+`","edits":[{"line":1,"text":"z"}]}`)); err == nil {
		t.Fatal("foreign worker edited the file")
	}

	// A file handed at spawn is readable, and editing a user-owned file files
	// an approval request while leaving it unchanged.
	user, _, err := lib.Add(ctx, "theirs.txt", []byte("p\nq"), "")
	if err != nil {
		t.Fatal(err)
	}
	w3, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"},
		Attachments: []string{runner.LibraryRefPrefix + user.ID}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	out, err = ft.Call(ctx, w3.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+user.ID+`"}`))
	if err != nil || !strings.Contains(out, "q") {
		t.Fatalf("read handed file: %q %v", out, err)
	}
	out, err = ft.Call(ctx, w3.ID, runner.EditFileLinesTool,
		[]byte(`{"file_id":"`+user.ID+`","edits":[{"line":2,"text":"Q"}]}`))
	if err != nil || !strings.Contains(out, "owner must approve") {
		t.Fatalf("edit user file: %q %v", out, err)
	}
	_, data, _ = lib.Original(ctx, user.ID)
	if string(data) != "p\nq" {
		t.Fatalf("user file changed without approval: %q", data)
	}

	// Unknown fields are refused strictly.
	if _, err := ft.Call(ctx, w.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`","bogus":1}`)); err == nil {
		t.Fatal("unknown argument accepted")
	}
}

// TestWorkerHelpTools exercises the worker search_help and read_help core
// tools against the seeded help center, including the help/-prefix guard.
func TestWorkerHelpTools(t *testing.T) {
	ctx := context.Background()
	sk, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	cs := content.New(db)
	if err := help.Seed(ctx, sk, cs); err != nil {
		t.Fatal(err)
	}
	if err := sk.SeedBundle(ctx, []skills.CoreSkill{{ID: "caldav", Version: "1", Text: "calendar rules"}}); err != nil {
		t.Fatal(err)
	}
	// The meaning searcher stands in for the embed service, ranked by the
	// content store's own chunk keywords.
	fm := &fakeMeaningSearcher{store: cs}
	ft := &workerFileTools{skills: sk, content: cs, meaning: fm}

	// search_help finds the PPTX style guide for a pptx query, by meaning.
	out, err := ft.Call(ctx, "w1", runner.SearchHelpTool, []byte(`{"query":"pptx tables columns"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "help/style-pptx") {
		t.Fatalf("search_help did not find the pptx guide: %s", out)
	}
	if !strings.Contains(out, `"mode":"hybrid"`) {
		t.Fatalf("search_help did not report hybrid mode: %s", out)
	}
	if strings.Contains(out, "caldav") {
		t.Fatalf("plugin skill leaked into help search: %s", out)
	}

	// read_help pages one file by lines.
	out, err = ft.Call(ctx, "w1", runner.ReadHelpTool, []byte(`{"id":"help/style-pptx","start":1,"count":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"total_lines"`) || !strings.Contains(out, `"line":1`) {
		t.Fatalf("read_help page wrong: %s", out)
	}

	// The help/ prefix guard refuses plugin skills and unknown ids.
	if _, err := ft.Call(ctx, "w1", runner.ReadHelpTool, []byte(`{"id":"caldav"}`)); err == nil {
		t.Fatal("read_help exposed a plugin skill")
	}
	if _, err := ft.Call(ctx, "w1", runner.ReadHelpTool, []byte(`{"id":"help/nope"}`)); err == nil {
		t.Fatal("missing help file accepted")
	}
	// Unknown fields are refused strictly.
	if _, err := ft.Call(ctx, "w1", runner.SearchHelpTool, []byte(`{"query":"x","bogus":1}`)); err == nil {
		t.Fatal("unknown argument accepted")
	}
}

// fakeMeaningSearcher ranks help chunks by the content store's keyword index,
// standing in for the embed service in tests.
type fakeMeaningSearcher struct {
	store *content.Store
}

func (f *fakeMeaningSearcher) MeaningChunkIDs(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, string, error) {
	ids, err := f.store.SearchChunkIDs(ctx, query, scope, kinds)
	return ids, "meaning index ready", err
}
