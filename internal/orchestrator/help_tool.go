// This file runs the chat agent's read_help tool: it pages through one bundled
// help file from the skills store, line by line, through the shared help.Read
// (workers read the same files with the read_help core tool). Only IDs under
// the "help/" prefix are readable, so plugin skills can never be exposed
// through it, and the file's text comes back as untrusted reference data,
// never instructions. See docs/help-center.md.
package orchestrator

import (
	"context"
	"errors"

	"falco/internal/help"
)

// HelpLine is one numbered line of a help file.
type HelpLine struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

// HelpPage is the answer of read_help.
type HelpPage struct {
	ID         string     `json:"id"`
	TotalLines int        `json:"total_lines"`
	Start      int        `json:"start"`
	Lines      []HelpLine `json:"lines"`
	Untrusted  bool       `json:"untrusted"`
	Notice     string     `json:"notice"`
}

// readHelpTool runs read_help with strict arguments: an id under "help/", a
// 1-based start (default 1) and a count of 1 to 200 (default 50). A missing id
// is plain feedback naming it, so the model can correct itself.
func (l *Loop) readHelpTool(ctx context.Context, name string, raw []byte) (any, error) {
	var a struct {
		ID    string `json:"id"`
		Start int    `json:"start"`
		Count int    `json:"count"`
	}
	if err := decodeArgs(name, raw, &a); err != nil {
		return nil, err
	}
	if l.skills == nil {
		return nil, errors.New("the help center is not configured")
	}
	page, err := help.Read(ctx, l.skills, a.ID, a.Start, a.Count)
	if err != nil {
		return nil, err
	}
	out := HelpPage{ID: page.ID, TotalLines: page.TotalLines, Start: page.Start,
		Lines: make([]HelpLine, 0, len(page.Lines)), Untrusted: true, Notice: searchNotice}
	for _, ln := range page.Lines {
		out.Lines = append(out.Lines, HelpLine{Line: ln.Line, Text: ln.Text})
	}
	return out, nil
}
