// This file runs the chat agent's read_help tool: it pages through one bundled
// help file from the skills store, line by line. Only IDs under the "help/"
// prefix are readable, so plugin skills can never be exposed through it,
// and the file's text comes back as untrusted reference data, never
// instructions. See docs/help-center.md.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"falco/internal/help"
	"falco/internal/skills"
)

const (
	// defaultHelpLines is the default page size of read_help.
	defaultHelpLines = 50
	// maxHelpLines bounds one read_help page (the published schema maximum).
	maxHelpLines = 200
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

// readHelpTool runs read_help with strict arguments: an id under "help/",
// a 1-based start (default 1) and a count of 1 to 200 (default 50). A missing
// id is plain feedback naming it, so the model can correct itself.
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
	if !strings.HasPrefix(a.ID, help.Prefix) {
		return nil, fmt.Errorf("read_help only reads bundled help files under %q, not %q", help.Prefix, a.ID)
	}
	if len(a.ID) > skills.MaxIDBytes {
		return nil, fmt.Errorf("help id is over %d bytes", skills.MaxIDBytes)
	}
	if a.Start == 0 {
		a.Start = 1
	}
	if a.Count == 0 {
		a.Count = defaultHelpLines
	}
	if a.Start < 1 || a.Count < 1 || a.Count > maxHelpLines {
		return nil, fmt.Errorf("invalid help page: start is 1-based and count is 1 to %d", maxHelpLines)
	}
	skill, err := l.skills.Get(ctx, a.ID)
	if errors.Is(err, skills.ErrNotFound) {
		return nil, fmt.Errorf("no help file %q; search area %q for the available ids", a.ID, areaHelp)
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(skill.Core.Text, "\n")
	if a.Start > len(lines) {
		return nil, fmt.Errorf("help file %q has %d lines; start %d is past the end", a.ID, len(lines), a.Start)
	}
	end := min(a.Start+a.Count, len(lines)+1)
	page := HelpPage{ID: a.ID, TotalLines: len(lines), Start: a.Start,
		Lines: make([]HelpLine, 0, end-a.Start), Untrusted: true, Notice: searchNotice}
	for n := a.Start; n < end; n++ {
		page.Lines = append(page.Lines, HelpLine{Line: n, Text: lines[n-1]})
	}
	return page, nil
}
