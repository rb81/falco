// Tests for line reading and line editing of Library text files: the pure
// edit application, ranged reads, and the ownership flow on edits.
package library

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestApplyLineEdits(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		edits   []LineEdit
		want    string
		wantErr bool
	}{
		{"rewrite one", "a\nb\nc", []LineEdit{{Line: 2, Text: "B"}}, "a\nB\nc", false},
		{"rewrite keeps trailing newline", "a\nb\n", []LineEdit{{Line: 1, Text: "x"}}, "x\nb\n", false},
		{"rewrite to blank", "a\nb\nc", []LineEdit{{Line: 2, Text: ""}}, "a\n\nc", false},
		{"delete range", "a\nb\nc\nd", []LineEdit{{DeleteFrom: 2, DeleteTo: 3}}, "a\nd", false},
		{"delete first line", "a\nb", []LineEdit{{DeleteFrom: 1, DeleteTo: 1}}, "b", false},
		{"rewrite and delete", "a\nb\nc\nd", []LineEdit{{Line: 1, Text: "A"}, {DeleteFrom: 3, DeleteTo: 4}}, "A\nb", false},
		{"line out of range", "a\nb", []LineEdit{{Line: 3, Text: "x"}}, "", true},
		{"delete out of range", "a\nb", []LineEdit{{DeleteFrom: 1, DeleteTo: 3}}, "", true},
		{"rewrite twice", "a\nb", []LineEdit{{Line: 1, Text: "x"}, {Line: 1, Text: "y"}}, "", true},
		{"overlapping deletes", "a\nb\nc", []LineEdit{{DeleteFrom: 1, DeleteTo: 2}, {DeleteFrom: 2, DeleteTo: 3}}, "", true},
		{"rewrite and delete same line", "a\nb", []LineEdit{{Line: 1, Text: "x"}, {DeleteFrom: 1, DeleteTo: 1}}, "", true},
		{"delete everything", "a\nb", []LineEdit{{DeleteFrom: 1, DeleteTo: 2}}, "", true},
		{"no edits", "a\nb", nil, "", true},
		{"multiline rewrite text", "a\nb", []LineEdit{{Line: 1, Text: "x\ny"}}, "", true},
		{"empty edit", "a\nb", []LineEdit{{}}, "", true},
		{"zero line", "a\nb", []LineEdit{{Line: 0, Text: "x"}}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := applyLineEdits(tc.text, tc.edits)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadLines(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, _, err := s.Add(ctx, "lines.txt", []byte("l1\nl2\nl3\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	// A range with numbers and the total.
	page, err := s.ReadLines(ctx, Visible{All: true}, f.ID, 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || page.First != 2 || len(page.Lines) != 2 ||
		page.Lines[0].Number != 2 || page.Lines[0].Text != "l2" || page.Lines[1].Text != "l3" {
		t.Fatalf("unexpected page: %+v", page)
	}
	if !page.Untrusted || page.Notice == "" {
		t.Fatal("page must carry the untrusted notice")
	}
	// Start beyond the file is refused.
	if _, err := s.ReadLines(ctx, Visible{All: true}, f.ID, 99, 1); err == nil {
		t.Fatal("start beyond the file accepted")
	}
	// The count cap is enforced.
	if _, err := s.ReadLines(ctx, Visible{All: true}, f.ID, 1, MaxLineReads+1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("count cap: %v", err)
	}
	// A non-text file is refused.
	pdf, _, err := s.Add(ctx, "doc.pdf", []byte("%PDF-1.4\nfake but detectable\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadLines(ctx, Visible{All: true}, pdf.ID, 1, 1); err == nil {
		t.Fatal("line read of a PDF accepted")
	}
}

func TestEditLinesForAgent(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)

	// A file the agent added changes at once.
	f, _, err := s.AddForAgent(ctx, "notes", "a\nb\nc")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.EditLinesForAgent(ctx, f.ID, []LineEdit{{Line: 2, Text: "B"}, {DeleteFrom: 3, DeleteTo: 3}})
	if err != nil || res.Request != nil {
		t.Fatalf("edit own: %+v %v", res, err)
	}
	_, data, err := s.Original(ctx, f.ID)
	if err != nil || string(data) != "a\nB" {
		t.Fatalf("original after edit: %q %v", data, err)
	}

	// A file the user added files a request and stays unchanged.
	user, _, err := s.Add(ctx, "theirs.txt", []byte("x\ny"), "")
	if err != nil {
		t.Fatal(err)
	}
	res, err = s.EditLinesForAgent(ctx, user.ID, []LineEdit{{Line: 2, Text: "Y"}})
	if err != nil || res.Request == nil {
		t.Fatalf("edit user file must file a request: %+v %v", res, err)
	}
	_, data, err = s.Original(ctx, user.ID)
	if err != nil || string(data) != "x\ny" {
		t.Fatalf("user file changed without approval: %q", data)
	}
	if !strings.Contains(res.Request.Preview, "Y") {
		t.Fatalf("request preview missing the proposed text: %+v", res.Request)
	}

	// Invalid edits change nothing.
	if _, err := s.EditLinesForAgent(ctx, f.ID, []LineEdit{{Line: 99, Text: "x"}}); err == nil {
		t.Fatal("invalid edit accepted")
	}
	_, data, _ = s.Original(ctx, f.ID)
	if string(data) != "a\nB" {
		t.Fatalf("file changed by a refused edit: %q", data)
	}

	// A non-text file is refused.
	pdf, _, err := s.Add(ctx, "doc.pdf", []byte("%PDF-1.4\nfake but detectable\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditLinesForAgent(ctx, pdf.ID, []LineEdit{{Line: 1, Text: "x"}}); err == nil {
		t.Fatal("line edit of a PDF accepted")
	}
}

// TestEditLinesForAgentHoldsAddLock checks that the read-compute-write of a
// line edit runs under the store's add lock: two edits started together must
// both land, not overwrite each other last-writer-wins.
func TestEditLinesForAgentHoldsAddLock(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, _, err := s.AddForAgent(ctx, "race.txt", "a\nb")
	if err != nil {
		t.Fatal(err)
	}
	// Hold the add lock while both edits start, so both read the original
	// before either can write. Serialized under the lock, each edit sees the
	// other's result and both changes land.
	s.addMu.Lock()
	done := make(chan error, 2)
	go func() {
		_, err := s.EditLinesForAgent(ctx, f.ID, []LineEdit{{Line: 1, Text: "A"}})
		done <- err
	}()
	go func() {
		_, err := s.EditLinesForAgent(ctx, f.ID, []LineEdit{{Line: 2, Text: "B"}})
		done <- err
	}()
	time.Sleep(200 * time.Millisecond) // let both goroutines reach the lock
	s.addMu.Unlock()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("edit: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("edit did not finish")
		}
	}
	_, data, err := s.Original(ctx, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "A\nB" {
		t.Fatalf("interleaved edits lost one change; file is %q", data)
	}
}
