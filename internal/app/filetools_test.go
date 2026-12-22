// Tests for the worker file-tools adapter: creation through the shared flow,
// line reads and edits gated to handed or self-created files, and the
// owner-approval flow on files the worker did not add.
package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/help"
	"falco/internal/inbox"
	"falco/internal/library"
	"falco/internal/runner"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
	"falco/internal/workers"
	"falco/internal/workertools"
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

// TestWorkerDuplicateCreateDoesNotGrantAccess checks the access boundary on a
// duplicate document_create: when the generated bytes already exist in the
// Library, the existing file is returned (reply carries duplicate and
// existing_author) but is NOT handed to the worker, so the worker may not
// read or edit it.
func TestWorkerDuplicateCreateDoesNotGrantAccess(t *testing.T) {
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
	ft := &workerFileTools{library: lib, workers: ws, created: map[string]map[string]bool{}}

	// The same create arguments produce the same bytes, so the second call is
	// a duplicate of the first worker's file.
	args := []byte(`{"kind":"narrative","narrative":{"format":"markdown","content":"| A |\n| --- |\n| x |\n"},"output":"csv","title":"dup"}`)
	w1, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 8, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ft.Call(ctx, w1.ID, runner.DocumentCreateTool, args); err != nil {
		t.Fatalf("first create: %v", err)
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	var id string
	for _, f := range files {
		if f.Name == "dup.csv" {
			id = f.ID
		}
	}
	if id == "" {
		t.Fatal("no dup.csv in the Library")
	}
	if !ft.mayAccess(ctx, w1.ID, id) {
		t.Fatal("the creating worker lost access to its own file")
	}

	w2, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 8, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	out2, err := ft.Call(ctx, w2.ID, runner.DocumentCreateTool, args)
	if err != nil {
		t.Fatalf("duplicate create: %v", err)
	}
	if !strings.Contains(out2, `"duplicate":true`) || !strings.Contains(out2, `"existing_author":"agent"`) {
		t.Fatalf("duplicate create reply lacks duplicate/existing_author fields: %s", out2)
	}
	if ft.mayAccess(ctx, w2.ID, id) {
		t.Fatal("a duplicate create handed the existing file to the worker")
	}
	if _, err := ft.Call(ctx, w2.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`"}`)); err == nil {
		t.Fatal("worker read a file that was only duplicate-created, not handed to it")
	}
	if _, err := ft.Call(ctx, w2.ID, runner.EditFileLinesTool, []byte(`{"file_id":"`+id+`","edits":[{"line":1,"text":"z"}]}`)); err == nil {
		t.Fatal("worker edited a file that was only duplicate-created, not handed to it")
	}
	// The worker that really created the file keeps access.
	if _, err := ft.Call(ctx, w1.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`"}`)); err != nil {
		t.Fatalf("creating worker cannot read its own file: %v", err)
	}
}

// TestDecodeStrictArgsRejectsTrailingJSON checks that tool arguments are
// exactly one JSON value: a second value or trailing garbage after the first
// object is refused, like the chat agent's operation decoder.
func TestDecodeStrictArgsRejectsTrailingJSON(t *testing.T) {
	var a struct {
		FileID string `json:"file_id"`
	}
	if err := decodeStrictArgs([]byte(`{"file_id":"a"}`), &a); err != nil {
		t.Fatalf("clean arguments refused: %v", err)
	}
	if err := decodeStrictArgs([]byte("{\"file_id\":\"a\"}\n\t "), &a); err != nil {
		t.Fatalf("trailing whitespace refused: %v", err)
	}
	if err := decodeStrictArgs([]byte(`{"file_id":"a"}{"file_id":"b"}`), &a); err == nil {
		t.Fatal("a second JSON value after the first was accepted")
	}
	if err := decodeStrictArgs([]byte(`{"file_id":"a"} oops`), &a); err == nil {
		t.Fatal("trailing garbage after the first value was accepted")
	}
}

// TestWorkerSearchHelpExcerptCap checks that a search_help hit's excerpt is
// capped at the same byte limit the chat agent's search uses
// (inbox.SearchMaxExcerptBytes), with a truncated flag.
func TestWorkerSearchHelpExcerptCap(t *testing.T) {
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
	// One help file with many long matching lines: joined, its excerpt is far
	// over the cap.
	line := "zebra " + strings.Repeat("padding ", 20) + "\n"
	if err := sk.SeedBundle(ctx, []skills.CoreSkill{{ID: "help/big", Version: "1", Text: strings.Repeat(line, 40)}}); err != nil {
		t.Fatal(err)
	}
	ft := &workerFileTools{skills: sk, content: cs}
	out, err := ft.Call(ctx, "w1", runner.SearchHelpTool, []byte(`{"query":"zebra","limit":5}`))
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Hits []struct {
			ID        string `json:"id"`
			Excerpt   string `json:"excerpt"`
			Truncated bool   `json:"excerpt_truncated"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("reply not JSON: %v (%s)", err, out)
	}
	var big *struct {
		ID        string `json:"id"`
		Excerpt   string `json:"excerpt"`
		Truncated bool   `json:"excerpt_truncated"`
	}
	for i := range reply.Hits {
		if reply.Hits[i].ID == "help/big" {
			big = &reply.Hits[i]
		}
	}
	if big == nil {
		t.Fatalf("help/big not in hits: %s", out)
	}
	if len(big.Excerpt) > inbox.SearchMaxExcerptBytes {
		t.Fatalf("excerpt is %d bytes, over the %d cap", len(big.Excerpt), inbox.SearchMaxExcerptBytes)
	}
	if !big.Truncated {
		t.Fatal("over-cap excerpt not marked truncated")
	}
}

// captureModel records the request it was given, as a runner.Model double.
type captureModel struct {
	req runner.Request
}

// Next stores the request and completes the turn.
func (m *captureModel) Next(_ context.Context, req runner.Request) (runner.Turn, error) {
	m.req = req
	return runner.Turn{Complete: &runner.Completion{Output: "o", Summary: "s"}}, nil
}

// TestWorkerModelFitsFileToolsDoc checks that the core file tools' doc is
// fitted into the worker instruction budget (maxWorkerInstructionBytes) instead
// of being appended whole past it.
func TestWorkerModelFitsFileToolsDoc(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	cm := &captureModel{}
	wm := &workerModel{inner: cm, tools: workertools.New(toolpolicy.NewStore(db))}
	// Leave little room: the doc must be cut to fit, not appended whole.
	base := strings.Repeat("x", maxWorkerInstructionBytes-512)
	req := runner.Request{Definition: workers.Definition{
		Goal: "g", Model: "m", Instructions: base, Tools: []string{runner.ReadFileLinesTool},
	}}
	if _, err := wm.Next(ctx, req); err != nil {
		t.Fatal(err)
	}
	got := cm.req.Definition.Instructions
	if len(got) > maxWorkerInstructionBytes {
		t.Fatalf("worker instructions are %d bytes, over the %d-byte cap", len(got), maxWorkerInstructionBytes)
	}
	if len(got) <= len(base) {
		t.Fatal("the file-tools doc was dropped instead of fitted into the room")
	}
}

// TestWorkerCreatedCleanupOnTerminal checks that a worker's created-files
// entry is dropped once the worker reaches a terminal state (the application
// calls forgetIfTerminal when a run ends), while a still-running worker keeps
// its entry.
func TestWorkerCreatedCleanupOnTerminal(t *testing.T) {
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
	ft := &workerFileTools{library: lib, workers: ws, created: map[string]map[string]bool{}}

	mk := func(tag string) (string, string) {
		w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 8, MaxSeconds: 30})
		if err != nil {
			t.Fatal(err)
		}
		args := []byte(`{"kind":"narrative","narrative":{"format":"markdown","content":"| ` + tag + ` |\n| --- |\n| x |\n"},"output":"csv","title":"cleanup-` + tag + `"}`)
		out, err := ft.Call(ctx, w.ID, runner.DocumentCreateTool, args)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			FileID string `json:"file_id"`
		}
		if err := json.Unmarshal([]byte(out), &reply); err != nil {
			t.Fatalf("create reply not JSON: %v (%s)", err, out)
		}
		return w.ID, reply.FileID
	}

	// A terminal worker loses its entry.
	wID, fileID := mk("one")
	if !ft.mayAccess(ctx, wID, fileID) {
		t.Fatal("creator must access its own file")
	}
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ws.Finish(ctx, wID, workers.Failed, workers.ExecutionError, "", ""); err != nil {
		t.Fatal(err)
	}
	ft.forgetIfTerminal(ctx, wID)
	if ft.mayAccess(ctx, wID, fileID) {
		t.Fatal("a terminal worker still has created-file access")
	}
	ft.mu.Lock()
	_, kept := ft.created[wID]
	ft.mu.Unlock()
	if kept {
		t.Fatal("the terminal worker's created-files entry was not dropped")
	}

	// A still-running worker keeps its entry.
	w2ID, file2ID := mk("two")
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	ft.forgetIfTerminal(ctx, w2ID)
	if !ft.mayAccess(ctx, w2ID, file2ID) {
		t.Fatal("a running worker lost its created-files entry")
	}
}
