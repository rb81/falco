// Tests for the agent's Library writes: authorship, edits limited to the
// agent's own files, and deletes of other files that wait for approval.
package library

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/approvals"
)

// TestCleanNameDotDot checks that a bare ".." (and names that reduce to it)
// falls back to the plain label instead of surviving as "..".
func TestCleanNameDotDot(t *testing.T) {
	for _, in := range []string{"..", "a/..", "../..", `..\..`, "x/../../.."} {
		if got := CleanName(in); got != "file" {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, "file")
		}
	}
}

// TestAgentAddAndEdit checks the agent's file is marked, named, converted and
// can be edited, and that edits convert the new text.
func TestAgentAddAndEdit(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, dup, err := s.AddForAgent(ctx, "notes", "first draft")
	if err != nil || dup || f.Author != AuthorAgent || f.Name != "notes.md" {
		t.Fatalf("add: %+v %v %v", f, dup, err)
	}
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := s.EditForAgent(ctx, f.ID, "", "second draft")
	g := res.File
	if err != nil || res.Request != nil || g.Name != "notes.md" || g.Status != StatusQueued || g.Size != int64(len("second draft")) {
		t.Fatalf("edit: %+v %v", g, err)
	}
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := s.Read(ctx, Visible{All: true}, f.ID, 1, 5)
	if err != nil || len(page.Chunks) != 1 || !strings.Contains(page.Chunks[0].Text, "second draft") {
		t.Fatalf("read after edit: %+v %v", page, err)
	}
}

// TestAgentRefusals checks the agent cannot write non-text, edit a user's file,
// or make two files identical.
func TestAgentRefusals(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	if _, _, err := s.AddForAgent(ctx, "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	if _, _, err := s.AddForAgent(ctx, "x.pdf", "%PDF-1.4 fake"); !errors.Is(err, ErrNotText) {
		t.Fatalf("pdf: %v", err)
	}
	user := addReady(t, s, "mine.txt", "user text", "")
	er, err := s.EditForAgent(ctx, user.ID, "", "changed")
	if err != nil || er.Request == nil || er.Request.Kind != RequestEdit {
		t.Fatalf("edit user file must file a request: %+v %v", er, err)
	}
	if _, data, _ := s.Original(ctx, user.ID); string(data) != "user text" {
		t.Fatalf("user file changed before approval: %q", data)
	}
	// A second edit replaces the waiting request instead of adding one.
	er2, err := s.EditForAgent(ctx, user.ID, "renamed", "changed again")
	if err != nil || er2.Request.ID != er.Request.ID || er2.Request.NewName != "renamed.md" {
		t.Fatalf("second edit: %+v %v", er2, err)
	}
	if n, _ := s.CountPendingDeletes(ctx); n != 1 {
		t.Fatalf("pending = %d", n)
	}
	if err := s.ApproveDelete(ctx, er.Request.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, user.ID)
	if _, data, _ := s.Original(ctx, user.ID); string(data) != "changed again" || got.Name != "renamed.md" || got.Author != AuthorUser {
		t.Fatalf("approved edit: %+v %q", got, data)
	}
	if _, err := s.EditForAgent(ctx, "missing-file-id", "", "changed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("edit missing: %v", err)
	}
	a, _, err := s.AddForAgent(ctx, "a.md", "agent text")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditForAgent(ctx, a.ID, "", "changed again"); !errors.Is(err, ErrSameContent) {
		t.Fatalf("same content: %v", err)
	}
}

// TestEditRequestSizeCap checks that a waiting edit request holds at most
// MaxRequestBytes of proposed text, so MaxPendingDeletes waiting requests
// cannot bloat the database outside the library quota. A larger proposal is
// refused whole (never truncated) and leaves any waiting request untouched.
func TestEditRequestSizeCap(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	user := addReady(t, s, "mine.txt", "user text", "")
	big := strings.Repeat("a", MaxRequestBytes+1)
	if _, err := s.EditForAgent(ctx, user.ID, "", big); !errors.Is(err, ErrRequestTooLarge) {
		t.Fatalf("over-cap edit request: %v", err)
	}
	if n, _ := s.CountPendingDeletes(ctx); n != 0 {
		t.Fatalf("refused request left a row: %d", n)
	}
	// Exactly at the cap is accepted.
	ok := strings.Repeat("b", MaxRequestBytes)
	res, err := s.EditForAgent(ctx, user.ID, "", ok)
	if err != nil || res.Request == nil {
		t.Fatalf("at-cap edit request: %+v %v", res, err)
	}
	// An over-cap newer proposal is refused and does not replace the waiting one.
	if _, err := s.EditForAgent(ctx, user.ID, "", big); !errors.Is(err, ErrRequestTooLarge) {
		t.Fatalf("over-cap replacement: %v", err)
	}
	if n, _ := s.CountPendingDeletes(ctx); n != 1 {
		t.Fatalf("pending = %d", n)
	}
	// Approving applies the complete stored text.
	if err := s.ApproveDelete(ctx, res.Request.ID); err != nil {
		t.Fatal(err)
	}
	if _, data, _ := s.Original(ctx, user.ID); string(data) != ok {
		t.Fatalf("approved edit applied %d bytes, want %d", len(data), len(ok))
	}
	// Line edits whose resulting text is over the cap are refused too, and
	// the file stays unchanged. The original is readable before conversion
	// finishes, so the file does not need to be ready.
	many := strings.Repeat("x\n", MaxRequestBytes/2+100)
	big2, _, err := s.Add(ctx, "big.txt", []byte(many), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditLinesForAgent(ctx, big2.ID, []LineEdit{{Line: 1, Text: "y"}}); !errors.Is(err, ErrRequestTooLarge) {
		t.Fatalf("over-cap line edit request: %v", err)
	}
	if _, data, _ := s.Original(ctx, big2.ID); string(data) != many {
		t.Fatalf("refused line edit changed the file: %d bytes", len(data))
	}
}

// TestAgentDuplicateKeepsAuthor checks ownership follows the user: the agent
// adding a user's bytes does not claim them, and a user adding the agent's
// bytes takes the file.
func TestAgentDuplicateKeepsAuthor(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	user := addReady(t, s, "mine.txt", "shared bytes", "")
	f, dup, err := s.AddForAgent(ctx, "copy.md", "shared bytes")
	if err != nil || !dup || f.ID != user.ID || f.Author != AuthorUser {
		t.Fatalf("agent duplicate: %+v %v %v", f, dup, err)
	}
	a, _, err := s.AddForAgent(ctx, "b.md", "agent bytes")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Upload(ctx, "c.txt", []byte("agent bytes"), "")
	if err != nil || !u.Duplicate || u.File.ID != a.ID || u.File.Author != AuthorUser {
		t.Fatalf("user duplicate: %+v %v", u, err)
	}
}

// TestAgentDelete checks an agent file goes at once, while another file only
// files one request, which approval carries out and rejection drops.
func TestAgentDelete(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	own, _, _ := s.AddForAgent(ctx, "own.md", "own")
	res, err := s.DeleteForAgent(ctx, own.ID)
	if err != nil || !res.Deleted || res.Request != nil {
		t.Fatalf("own delete: %+v %v", res, err)
	}
	if _, err := s.Get(ctx, own.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
	user := addReady(t, s, "theirs.txt", "theirs", "")
	res, err = s.DeleteForAgent(ctx, user.ID)
	if err != nil || res.Deleted || res.Request == nil || res.Request.Status != DeletePending {
		t.Fatalf("request: %+v %v", res, err)
	}
	again, err := s.DeleteForAgent(ctx, user.ID)
	if err != nil || again.Request.ID != res.Request.ID {
		t.Fatalf("second request should reuse the first: %+v %v", again, err)
	}
	if n, _ := s.CountPendingDeletes(ctx); n != 1 {
		t.Fatalf("pending %d", n)
	}
	if _, err := s.Get(ctx, user.ID); err != nil {
		t.Fatalf("file must stay until approval: %v", err)
	}
	if err := s.RejectDelete(ctx, res.Request.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, user.ID); err != nil {
		t.Fatalf("rejected delete removed the file: %v", err)
	}
	res, _ = s.DeleteForAgent(ctx, user.ID)
	if err := s.ApproveDelete(ctx, res.Request.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approved delete kept the file: %v", err)
	}
	if err := s.ApproveDelete(ctx, res.Request.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("decided request approved again: %v", err)
	}
}

// TestDeleteRequestClosesWhenFileGone checks a request is dropped when the
// user deletes the file first.
func TestDeleteRequestClosesWhenFileGone(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	user := addReady(t, s, "theirs.txt", "theirs", "")
	if _, err := s.DeleteForAgent(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountPendingDeletes(ctx); err != nil || n != 0 {
		t.Fatalf("pending after user delete: %d %v", n, err)
	}
}

// TestAgentDuplicateDoesNotRescope checks the agent writing a user's exact
// bytes leaves the file's workspace tags alone.
func TestAgentDuplicateDoesNotRescope(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	user := addReady(t, s, "mine.txt", "scoped text", "w1")
	if _, dup, err := s.AddForAgent(ctx, "x.md", "scoped text"); err != nil || !dup {
		t.Fatalf("duplicate: %v %v", dup, err)
	}
	got, err := s.Get(ctx, user.ID)
	if err != nil || len(got.Workspaces) != 1 || got.Workspaces[0] != "w1" {
		t.Fatalf("tags changed: %+v %v", got, err)
	}
}

// TestAgentAddFile checks the agent can save a generated file of a supported
// binary-or-text format, that unsupported bytes are refused, and that a
// duplicate keeps the author it already has.
func TestAgentAddFile(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	csv := []byte("name,qty\nalpha,1\n")
	f, dup, err := s.AddFileForAgent(ctx, "report.csv", csv)
	if err != nil || dup || f.Author != AuthorAgent || f.Name != "report.csv" {
		t.Fatalf("add file: %+v %v %v", f, dup, err)
	}
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := s.Read(ctx, Visible{All: true}, f.ID, 1, 5)
	if err != nil || len(page.Chunks) == 0 || !strings.Contains(page.Chunks[0].Text, "alpha") {
		t.Fatalf("read generated file: %+v %v", page, err)
	}
	// Unsupported bytes and empty input are refused.
	if _, _, err := s.AddFileForAgent(ctx, "bad.bin", []byte{0, 1, 2, 3, 4}); err == nil {
		t.Fatal("unsupported bytes accepted")
	}
	if _, _, err := s.AddFileForAgent(ctx, "empty.txt", nil); err == nil {
		t.Fatal("empty file accepted")
	}
	// A duplicate keeps the author it already has: the agent cannot claim
	// a file the owner added.
	user, _, err := s.Add(ctx, "user-copy.txt", []byte("shared words"), "")
	if err != nil {
		t.Fatal(err)
	}
	f2, dup, err := s.AddFileForAgent(ctx, "agent-copy.txt", []byte("shared words"))
	if err != nil || !dup || f2.ID != user.ID || f2.Author != AuthorUser {
		t.Fatalf("duplicate: %+v %v %v", f2, dup, err)
	}
}

// TestDeleteDecisionReceipts checks that rejecting and approving a delete
// request each leave an immutable receipt of the decision.
func TestDeleteDecisionReceipts(t *testing.T) {
	ctx := context.Background()
	s, db := open(t)
	user := addReady(t, s, "theirs.txt", "theirs", "")
	res, err := s.DeleteForAgent(ctx, user.ID)
	if err != nil || res.Request == nil {
		t.Fatalf("request: %+v %v", res, err)
	}
	if err := s.RejectDelete(ctx, res.Request.ID); err != nil {
		t.Fatal(err)
	}
	res2, err := s.DeleteForAgent(ctx, user.ID)
	if err != nil || res2.Request == nil {
		t.Fatalf("second request: %+v %v", res2, err)
	}
	if err := s.ApproveDelete(ctx, res2.Request.ID); err != nil {
		t.Fatal(err)
	}
	receipts, total, err := approvals.List(ctx, db, approvals.KindLibrary, 50, 0)
	if err != nil || total != 2 || len(receipts) != 2 {
		t.Fatalf("receipts: %v total=%d len=%d", err, total, len(receipts))
	}
	if receipts[0].Decision != approvals.DecisionApproved || receipts[1].Decision != approvals.DecisionRejected {
		t.Fatalf("decisions not newest first: %+v", receipts)
	}
	if receipts[0].Summary == "" {
		t.Fatalf("receipt summary empty: %+v", receipts[0])
	}
}
