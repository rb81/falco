// This file reads and edits Library text files by line. ReadLines returns a
// 1-based line range of a text file's original content; EditLinesForAgent
// applies targeted line rewrites and deletions. Line edits follow the same
// ownership rules as whole-text edits: a file the agent added changes at
// once; any other file files a request that waits for the owner, and nothing
// changes until they approve.
package library

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"falco/internal/docconv"
)

// Line tool limits. Fixed, so a caller cannot choose its own budget.
const (
	// MaxLineReads caps the lines one read returns.
	MaxLineReads = 200
	// MaxLineEdits caps the edits in one call.
	MaxLineEdits = 100
	// MaxLineBytes caps the text of one rewritten line.
	MaxLineBytes = 4 << 10
	// maxLineReadBytes caps the text one line read returns; a wider range is
	// refused, never truncated.
	maxLineReadBytes = 24 << 10
)

// LineEdit is one targeted change to a text file. Exactly one operation is
// set: a rewrite (Line, with Text) or a deletion (DeleteFrom and DeleteTo).
// Line numbers are 1-based and refer to the file as it is before the edits.
type LineEdit struct {
	Line       int    `json:"line,omitempty"`
	Text       string `json:"text,omitempty"`
	DeleteFrom int    `json:"delete_from,omitempty"`
	DeleteTo   int    `json:"delete_to,omitempty"`
}

// NumberedLine is one line of a file with its 1-based number.
type NumberedLine struct {
	Number int
	Text   string
}

// LinePage is one range of a text file's original lines.
type LinePage struct {
	FileID string
	Name   string
	Lines  []NumberedLine
	// First is the one-based number of Lines[0]; Total is the file's line count.
	First, Total int
	Untrusted    bool
	Notice       string
}

// splitLines splits text into lines. A trailing newline is remembered so an
// edit can put it back; it does not count as a line of its own.
func splitLines(text string) (lines []string, trailingNL bool) {
	lines = strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
		trailingNL = true
	}
	return lines, trailingNL
}

// applyLineEdits applies targeted rewrites and deletions to text and returns
// the new text. All line numbers refer to the original lines; a line may be
// rewritten at most once, delete ranges may not overlap, and no line may be
// both rewritten and deleted. The result must keep at least one line.
func applyLineEdits(text string, edits []LineEdit) (string, error) {
	if len(edits) < 1 || len(edits) > MaxLineEdits {
		return "", fmt.Errorf("%w: give 1 to %d edits", ErrInvalid, MaxLineEdits)
	}
	lines, trailingNL := splitLines(text)
	total := len(lines)
	rewritten := map[int]string{}
	deleted := map[int]bool{}
	for i, e := range edits {
		where := fmt.Sprintf("edit %d", i+1)
		isRewrite := e.Line != 0 || e.Text != ""
		isDelete := e.DeleteFrom != 0 || e.DeleteTo != 0
		if isRewrite == isDelete {
			return "", fmt.Errorf("%w: %s must be either a rewrite (line and text) or a deletion (delete_from and delete_to)", ErrInvalid, where)
		}
		if isRewrite {
			if e.Line < 1 || e.Line > total {
				return "", fmt.Errorf("%w: %s names line %d but the file has %d lines", ErrInvalid, where, e.Line, total)
			}
			if _, dup := rewritten[e.Line]; dup {
				return "", fmt.Errorf("%w: %s rewrites line %d twice", ErrInvalid, where, e.Line)
			}
			if deleted[e.Line] {
				return "", fmt.Errorf("%w: %s rewrites line %d which a deletion removes", ErrInvalid, where, e.Line)
			}
			if strings.ContainsAny(e.Text, "\r\n") {
				return "", fmt.Errorf("%w: %s text must be a single line", ErrInvalid, where)
			}
			if len(e.Text) > MaxLineBytes {
				return "", fmt.Errorf("%w: %s text is over %d bytes", ErrInvalid, where, MaxLineBytes)
			}
			rewritten[e.Line] = e.Text
		} else {
			if e.DeleteFrom < 1 || e.DeleteTo < e.DeleteFrom || e.DeleteTo > total {
				return "", fmt.Errorf("%w: %s delete range %d-%d is outside the file's %d lines", ErrInvalid, where, e.DeleteFrom, e.DeleteTo, total)
			}
			for n := e.DeleteFrom; n <= e.DeleteTo; n++ {
				if deleted[n] {
					return "", fmt.Errorf("%w: %s deletes line %d twice", ErrInvalid, where, n)
				}
				if _, rw := rewritten[n]; rw {
					return "", fmt.Errorf("%w: %s deletes line %d which a rewrite changes", ErrInvalid, where, n)
				}
				deleted[n] = true
			}
		}
	}
	out := make([]string, 0, total)
	for n, line := range lines {
		if deleted[n+1] {
			continue
		}
		if replacement, ok := rewritten[n+1]; ok {
			out = append(out, replacement)
		} else {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return "", fmt.Errorf("%w: the edits remove every line; delete the file instead", ErrInvalid)
	}
	result := strings.Join(out, "\n")
	if trailingNL {
		result += "\n"
	}
	return result, nil
}

// ReadLines returns a 1-based line range of a text file's original content.
// Only text-format files (text, Markdown, CSV) have lines; other formats are
// refused. The original is readable before conversion finishes. A range whose
// text exceeds the byte cap is refused, never cut short.
func (s *Store) ReadLines(ctx context.Context, v Visible, id string, start, count int) (LinePage, error) {
	if start < 1 || count < 1 || count > MaxLineReads {
		return LinePage{}, ErrInvalid
	}
	f, err := s.visible(ctx, v, id)
	if err != nil {
		return LinePage{}, err
	}
	if f.Format != string(docconv.Text) {
		return LinePage{}, fmt.Errorf("%w: line reading needs a text file; this one is %s", ErrInvalid, f.Format)
	}
	_, data, err := s.Original(ctx, id)
	if err != nil {
		return LinePage{}, err
	}
	lines, _ := splitLines(string(data))
	if start > len(lines) {
		return LinePage{}, fmt.Errorf("%w: the file has %d lines", ErrInvalid, len(lines))
	}
	end := start + count - 1
	if end > len(lines) {
		end = len(lines)
	}
	size := 0
	for n := start; n <= end; n++ {
		size += len(lines[n-1]) + 1
	}
	if size > maxLineReadBytes {
		return LinePage{}, fmt.Errorf("%w: lines %d to %d are over %d bytes; ask for fewer lines", ErrInvalid, start, end, maxLineReadBytes)
	}
	page := LinePage{FileID: f.ID, Name: f.Name, First: start, Total: len(lines), Untrusted: true, Notice: Notice}
	for n := start; n <= end; n++ {
		page.Lines = append(page.Lines, NumberedLine{Number: n, Text: lines[n-1]})
	}
	return page, nil
}

// EditLinesForAgent applies targeted line rewrites and deletions to a text
// file. A file the agent added changes at once and is indexed again; any
// other file files an edit request holding the proposed text, and nothing
// changes until the owner approves. Line numbers refer to the file as it is
// now, so callers should read the lines first. The whole read-compute-write
// runs under the store's add lock, so two edits started together apply one
// after the other instead of overwriting each other.
func (s *Store) EditLinesForAgent(ctx context.Context, id string, edits []LineEdit) (AgentEditResult, error) {
	s.addMu.Lock()
	defer s.addMu.Unlock()
	f, err := s.Get(ctx, id)
	if err != nil {
		return AgentEditResult{}, err
	}
	if f.Format != string(docconv.Text) {
		return AgentEditResult{}, fmt.Errorf("%w: line edits need a text file; this one is %s", ErrInvalid, f.Format)
	}
	_, data, err := s.Original(ctx, id)
	if err != nil {
		return AgentEditResult{}, err
	}
	newText, err := applyLineEdits(string(data), edits)
	if err != nil {
		return AgentEditResult{}, err
	}
	if err := checkText([]byte(newText)); err != nil {
		return AgentEditResult{}, err
	}
	if f.Author == AuthorAgent {
		// applyEditLocked: the add lock is already held for the whole call.
		err := s.applyEditLocked(ctx, id, "", []byte(newText), true)
		if err == nil {
			f, err = s.Get(ctx, id)
			return AgentEditResult{File: f}, err
		}
		if !errors.Is(err, errNotAgentFile) {
			return AgentEditResult{}, err
		}
	}
	return s.fileEditRequest(ctx, f, "", []byte(newText))
}
