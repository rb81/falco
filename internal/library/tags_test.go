// Tests for files that belong to several workspaces: visibility for member,
// non-member and no-workspace askers, tag changes taking effect in search
// without re-indexing, duplicate uploads merging tags, the global rule, the
// last-tag rule and the workspace-delete helpers.
package library

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// visibleNames lists the names of files an asker finds with a keyword search.
func visibleNames(t *testing.T, s *Store, v Visible) string {
	t.Helper()
	page, err := s.Search(context.Background(), v, "heron", 0, 20, "keyword")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, h := range page.Hits {
		out = append(out, h.Name)
	}
	return strings.Join(sorted(out), ",")
}

// TestSharedFileVisibility checks one file tagged with two workspaces: both see
// it in search, read and list; a third workspace and a chat with no workspace
// do not; and no copy of the text is stored per workspace.
func TestSharedFileVisibility(t *testing.T) {
	ctx := context.Background()
	s, db := open(t)
	if _, err := db.Exec(`INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES ('w3', 'w3', 'w3', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	f := addReady(t, s, "shared.txt", "heron notes", "w1")
	if err := s.SetWorkspaces(ctx, f.ID, []string{"w2", "w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	f, _ = s.Get(ctx, f.ID)
	if !reflect.DeepEqual(f.Workspaces, []string{"w1", "w2"}) {
		t.Fatalf("tags %v", f.Workspaces)
	}
	for _, v := range []Visible{{Workspace: "w1"}, {Workspace: "w2"}, {All: true}} {
		if got := visibleNames(t, s, v); got != "shared.txt" {
			t.Errorf("%+v sees %q", v, got)
		}
		if _, err := s.Read(ctx, v, f.ID, 1, 1); err != nil {
			t.Errorf("%+v read: %v", v, err)
		}
		if l, err := s.ListForAgent(ctx, v, 0, 10); err != nil || len(l.Files) != 1 {
			t.Errorf("%+v list: %+v %v", v, l, err)
		}
	}
	for _, v := range []Visible{{Workspace: "w3"}, {}} {
		if got := visibleNames(t, s, v); got != "" {
			t.Errorf("%+v must not see the file, saw %q", v, got)
		}
		if _, err := s.Read(ctx, v, f.ID, 1, 1); !errors.Is(err, ErrNotFound) {
			t.Errorf("%+v read: %v", v, err)
		}
		if l, _ := s.ListForAgent(ctx, v, 0, 10); len(l.Files) != 0 {
			t.Errorf("%+v list: %+v", v, l)
		}
	}
	var items int
	if err := db.QueryRow(`SELECT count(*) FROM content_items WHERE kind = 'library'`).Scan(&items); err != nil || items != 1 {
		t.Fatalf("text stored %d times: %v", items, err)
	}
	// Each asker is told only about its own workspace, and how many others share.
	l, _ := s.ListForAgent(ctx, Visible{Workspace: "w1"}, 0, 10)
	e := l.Files[0]
	if e.Scope != "workspace" || len(e.Workspaces) != 1 || e.Workspaces[0].ID != "w1" || e.OtherWorkspaces != 1 {
		t.Fatalf("entry scope: %+v", e)
	}
	p, _ := s.Search(ctx, Visible{Workspace: "w2"}, "heron", 0, 5, "keyword")
	if h := p.Hits[0]; h.Scope != "workspace" || h.Workspaces[0].ID != "w2" || h.OtherWorkspaces != 1 {
		t.Fatalf("hit scope: %+v", h)
	}
	if l, _ = s.ListForAgent(ctx, Visible{All: true}, 0, 10); len(l.Files[0].Workspaces) != 2 {
		t.Fatalf("the Library page sees every tag: %+v", l.Files[0])
	}
}

// TestTagChangeNeedsNoReindex checks search follows tag changes at once and
// that the file is never queued for conversion again by them.
func TestTagChangeNeedsNoReindex(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f := addReady(t, s, "a.txt", "heron facts", "w1")
	if got := visibleNames(t, s, Visible{Workspace: "w2"}); got != "" {
		t.Fatalf("w2 sees %q", got)
	}
	if err := s.SetWorkspaces(ctx, f.ID, []string{"w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	if got := visibleNames(t, s, Visible{Workspace: "w2"}); got != "a.txt" {
		t.Fatalf("after adding w2: %q", got)
	}
	if err := s.SetWorkspaces(ctx, f.ID, []string{"w2"}); err != nil {
		t.Fatal(err)
	}
	if got := visibleNames(t, s, Visible{Workspace: "w1"}); got != "" {
		t.Fatalf("after removing w1: %q", got)
	}
	if err := s.SetWorkspaces(ctx, f.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := visibleNames(t, s, Visible{}); got != "a.txt" {
		t.Fatalf("after going global: %q", got)
	}
	if got, _ := s.Get(ctx, f.ID); got.Status != StatusReady {
		t.Fatalf("tags must not requeue the file: %+v", got)
	}
	if err := s.SetWorkspaces(ctx, f.ID, []string{"w1", "nope"}); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("unknown workspace: %v", err)
	}
	if got, _ := s.Get(ctx, f.ID); len(got.Workspaces) != 0 {
		t.Fatalf("a refused change must change nothing: %v", got.Workspaces)
	}
	if err := s.SetWorkspaces(ctx, "missing", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown file: %v", err)
	}
}

// TestDuplicateUploadMergesTags checks the rules for the same bytes uploaded
// again: add the workspace, keep a global file global, make global on request,
// and use no extra space.
func TestDuplicateUploadMergesTags(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	s.Quota = 50
	data := []byte("heron " + strings.Repeat("x", 30))
	first, err := s.Upload(ctx, "a.txt", data, "w1")
	if err != nil || first.Duplicate || first.TagsChanged {
		t.Fatalf("first: %+v %v", first, err)
	}
	up, err := s.Upload(ctx, "b.txt", data, "w2")
	if err != nil || !up.Duplicate || !up.TagsChanged || up.File.ID != first.File.ID || !reflect.DeepEqual(up.File.Workspaces, []string{"w1", "w2"}) {
		t.Fatalf("add workspace: %+v %v", up, err)
	}
	if up, _ = s.Upload(ctx, "b.txt", data, "w2"); up.TagsChanged {
		t.Fatalf("already tagged: %+v", up)
	}
	if up, err = s.Upload(ctx, "b.txt", data, "nope"); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("unknown workspace on a duplicate: %+v %v", up, err)
	}
	if up, _ = s.Upload(ctx, "c.txt", data, ""); !up.TagsChanged || len(up.File.Workspaces) != 0 {
		t.Fatalf("global request: %+v", up)
	}
	if up, _ = s.Upload(ctx, "c.txt", data, "w1"); up.TagsChanged || len(up.File.Workspaces) != 0 {
		t.Fatalf("a global file stays global: %+v", up)
	}
	if u, _ := s.Usage(ctx); u.Files != 1 || u.Bytes != int64(len(data)) {
		t.Fatalf("space counted once: %+v", u)
	}
}

// TestRemoveWorkspaceLastTag checks removing one tag, and the required choice
// for the last one.
func TestRemoveWorkspaceLastTag(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f := addReady(t, s, "a.txt", "heron facts", "w1")
	if err := s.SetWorkspaces(ctx, f.ID, []string{"w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	if del, err := s.RemoveWorkspace(ctx, f.ID, "w1", LastTagUnset); err != nil || del {
		t.Fatalf("remove one: %v %v", del, err)
	}
	if got, _ := s.Get(ctx, f.ID); !reflect.DeepEqual(got.Workspaces, []string{"w2"}) {
		t.Fatalf("tags %v", got.Workspaces)
	}
	if del, err := s.RemoveWorkspace(ctx, f.ID, "w1", LastTagUnset); err != nil || del {
		t.Fatalf("removing a tag the file lacks is a no-op: %v %v", del, err)
	}
	if _, err := s.RemoveWorkspace(ctx, f.ID, "w2", LastTagUnset); !errors.Is(err, ErrLastTag) {
		t.Fatalf("last tag without choice: %v", err)
	}
	if got, _ := s.Get(ctx, f.ID); len(got.Workspaces) != 1 {
		t.Fatal("refusal must change nothing")
	}
	if _, err := s.RemoveWorkspace(ctx, f.ID, "w2", LastTag("maybe")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad choice: %v", err)
	}
	if del, err := s.RemoveWorkspace(ctx, f.ID, "w2", LastTagGlobal); err != nil || del {
		t.Fatalf("to global: %v %v", del, err)
	}
	if got, _ := s.Get(ctx, f.ID); len(got.Workspaces) != 0 {
		t.Fatalf("not global: %v", got.Workspaces)
	}
	if err := s.SetWorkspaces(ctx, f.ID, []string{"w1"}); err != nil {
		t.Fatal(err)
	}
	if del, err := s.RemoveWorkspace(ctx, f.ID, "w1", LastTagDelete); err != nil || !del {
		t.Fatalf("delete: %v %v", del, err)
	}
	if _, err := s.Get(ctx, f.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("file remains: %v", err)
	}
	if _, err := s.RemoveWorkspace(ctx, "missing", "w1", LastTagGlobal); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown file: %v", err)
	}
}

// TestWorkspaceDeleteHelpers checks that only files tagged with the workspace
// alone are counted, purged or promoted, and others just lose the tag.
func TestWorkspaceDeleteHelpers(t *testing.T) {
	ctx := context.Background()
	for _, purge := range []bool{true, false} {
		s, db := open(t)
		only := addReady(t, s, "only.txt", "heron only", "w1")
		both := addReady(t, s, "both.txt", "heron both", "w1")
		if err := s.SetWorkspaces(ctx, both.ID, []string{"w1", "w2"}); err != nil {
			t.Fatal(err)
		}
		other := addReady(t, s, "other.txt", "heron other", "w2")
		if n, err := CountWorkspace(ctx, db, "w1"); err != nil || n != 1 {
			t.Fatalf("orphans %d %v", n, err)
		}
		tx, _ := db.BeginTx(ctx, nil)
		var err error
		if purge {
			err = PurgeWorkspaceTx(ctx, tx, "w1")
		} else {
			err = PromoteWorkspaceTx(ctx, tx, "w1")
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, only.ID)
		switch {
		case purge && !errors.Is(err, ErrNotFound):
			t.Fatalf("purge kept the orphan: %v", err)
		case !purge && (err != nil || len(got.Workspaces) != 0):
			t.Fatalf("promote: %+v %v", got, err)
		}
		if b, _ := s.Get(ctx, both.ID); !reflect.DeepEqual(b.Workspaces, []string{"w2"}) {
			t.Fatalf("shared file tags %v", b.Workspaces)
		}
		if o, _ := s.Get(ctx, other.ID); !reflect.DeepEqual(o.Workspaces, []string{"w2"}) {
			t.Fatalf("unrelated file tags %v", o.Workspaces)
		}
	}
}
