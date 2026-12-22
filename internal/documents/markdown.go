// This file parses Markdown input with goldmark (MIT licence, CommonMark plus
// the GFM extensions: tables with alignment, strikethrough, task lists and
// autolinks) into the package's own block and span model, which every
// generator (PDF, DOCX, PPTX, CSV, XLSX, Markdown, text) then projects from.
// One parser means one meaning of the input in every format. Content that no
// format can show (images, raw HTML, link destinations outside the http/https/
// mailto allowlist) is counted and returned as a warning, never dropped
// silently. Plain-text input is not parsed; it becomes paragraph blocks
// (textBlocks).
package documents

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// span is one run of text with inline styling. Spans are flat: nesting from
// the source (e.g. bold inside a link) is resolved into the flags by the
// parser walk.
type span struct {
	text   string
	bold   bool
	italic bool
	code   bool
	strike bool
	link   string // URL when the span is a link
}

// mdBlock is one parsed Markdown block.
type mdBlock struct {
	kind   string    // "heading", "para", "list", "table", "quote", "code", "hr"
	level  int       // heading level 1-6
	spans  []span    // heading and paragraph text; a code block is one code span
	lang   string    // fenced code block's info string (not rendered)
	list   *mdList   // list blocks
	table  *mdTable  // table blocks
	blocks []mdBlock // quote children
}

// mdList is an ordered or unordered list. depth is the list's nesting level,
// already capped at maxListDepth-1 by walkList.
type mdList struct {
	ordered bool
	start   int
	depth   int
	items   []mdListItem
}

// mdListItem is one list item, with an optional task checkbox and an
// optional nested list.
type mdListItem struct {
	spans    []span
	task     *bool // nil when not a task item
	children *mdList
}

// mdTable is a pipe table: row 0 is the header when header is true, aligns
// holds one of "", "l", "c", "r" per column.
type mdTable struct {
	header bool
	aligns []string
	rows   [][]string
}

// mdParser is the shared goldmark parser with the GFM extensions.
var mdParser = goldmark.New(goldmark.WithExtensions(extension.GFM))

// maxQuoteDepth caps blockquote nesting; deeper quotes flatten to paragraphs.
const maxQuoteDepth = 4

// maxListDepth caps list nesting, mirroring the quote cap; deeper levels are
// flattened to the cap so the emitted list levels stay bounded (the DOCX
// numbering part defines a fixed set of levels and PDF indents grow with
// depth).
const maxListDepth = 8

// linkSchemes is the allowlist of URL schemes a generated file may link to.
// Link destinations come from untrusted narrative text and end up as
// clickable annotations in PDF, DOCX and PPTX, so only these schemes are
// kept; anything else renders as plain text.
var linkSchemes = map[string]bool{"http": true, "https": true, "mailto": true}

// sanitizeLinkDest checks one parsed link destination against the scheme
// allowlist and returns the destination to keep, or "" when the link must
// render as plain text. Control characters are stripped first: browsers
// ignore them inside URLs, so an obfuscated scheme like "java\tscript:" must
// not slip past the check. Dropped links are counted so the result's warnings
// name them.
func sanitizeLinkDest(raw string, w *mdWarnings) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	dest := b.String()
	if i := strings.IndexByte(dest, ':'); i >= 0 && linkSchemes[strings.ToLower(dest[:i])] {
		return dest
	}
	w.links++
	return ""
}

// mdWarnings collects what the input contains but no format can render.
type mdWarnings struct {
	images int
	html   int // raw HTML, inline spans and blocks
	links  int // link destinations outside the scheme allowlist
}

// strings returns the plain-language warnings, or nil when nothing was lost.
func (w *mdWarnings) strings() []string {
	var out []string
	if w.images > 0 {
		out = append(out, strconv.Itoa(w.images)+plural(w.images, " image is", " images are")+" not rendered")
	}
	if w.html > 0 {
		out = append(out, strconv.Itoa(w.html)+plural(w.html, " raw HTML part is", " raw HTML parts are")+" not rendered")
	}
	if w.links > 0 {
		out = append(out, strconv.Itoa(w.links)+plural(w.links, " link is", " links are")+
			" rendered as plain text: only http, https and mailto destinations are kept")
	}
	return out
}

// plural picks the singular or plural verb form.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// parseMarkdown parses Markdown content into blocks and returns warnings for
// anything not representable (images, raw HTML).
func parseMarkdown(content string) ([]mdBlock, []string) {
	src := []byte(content)
	doc := mdParser.Parser().Parse(text.NewReader(src))
	w := &mdWarnings{}
	blocks := walkBlocks(doc, src, w, 0)
	return blocks, w.strings()
}

// walkBlocks converts a node's children to mdBlocks. depth caps quote
// nesting.
func walkBlocks(n ast.Node, src []byte, w *mdWarnings, depth int) []mdBlock {
	var out []mdBlock
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch node := c.(type) {
		case *ast.Heading:
			out = append(out, mdBlock{kind: "heading", level: node.Level, spans: walkInline(c, src, w, inlineCtx{})})
		case *ast.Paragraph, *ast.TextBlock:
			out = append(out, mdBlock{kind: "para", spans: walkInline(c, src, w, inlineCtx{})})
		case *ast.List:
			out = append(out, mdBlock{kind: "list", list: walkList(node, src, w, 0)})
		case *ast.Blockquote:
			if depth < maxQuoteDepth {
				out = append(out, mdBlock{kind: "quote", blocks: walkBlocks(node, src, w, depth+1)})
			} else {
				out = append(out, mdBlock{kind: "para", spans: walkInline(node, src, w, inlineCtx{})})
			}
		case *extast.Table:
			out = append(out, mdBlock{kind: "table", table: walkTable(node, src, w)})
		case *ast.FencedCodeBlock:
			out = append(out, mdBlock{kind: "code", lang: string(node.Language(src)), spans: []span{{text: codeText(node, src), code: true}}})
		case *ast.CodeBlock:
			out = append(out, mdBlock{kind: "code", spans: []span{{text: codeText(node, src), code: true}}})
		case *ast.ThematicBreak:
			out = append(out, mdBlock{kind: "hr"})
		case *ast.HTMLBlock:
			w.html++
		default:
			// Unknown container: keep its text rather than dropping it.
			if c.HasChildren() {
				out = append(out, walkBlocks(c, src, w, depth)...)
			}
		}
	}
	return out
}

// walkList converts an ast.List to an mdList. depth is the list's own nesting
// level; a nested list deeper than maxListDepth is flattened to the cap, so
// no emitted list level exceeds maxListDepth-1.
func walkList(n *ast.List, src []byte, w *mdWarnings, depth int) *mdList {
	l := &mdList{ordered: n.Marker == '.' || n.Marker == ')', start: n.Start, depth: depth}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		item, ok := c.(*ast.ListItem)
		if !ok {
			continue
		}
		li := mdListItem{}
		for ic := item.FirstChild(); ic != nil; ic = ic.NextSibling() {
			switch child := ic.(type) {
			case *ast.List:
				// Flatten nesting deeper than the cap to the cap, so no
				// emitted list level exceeds maxListDepth-1.
				childDepth := depth + 1
				if childDepth >= maxListDepth {
					childDepth = maxListDepth - 1
				}
				li.children = walkList(child, src, w, childDepth)
			case *ast.Paragraph, *ast.TextBlock:
				// A GFM task checkbox sits as the first inline child.
				if cb := firstChildOf(child, func(n ast.Node) bool {
					_, ok := n.(*extast.TaskCheckBox)
					return ok
				}); cb != nil {
					checked := cb.(*extast.TaskCheckBox).IsChecked
					li.task = &checked
				}
				li.spans = append(li.spans, walkInline(child, src, w, inlineCtx{})...)
			}
		}
		l.items = append(l.items, li)
	}
	return l
}

// walkTable converts a GFM table: the header row becomes row 0 with
// header=true, alignments come from the table node.
func walkTable(n *extast.Table, src []byte, w *mdWarnings) *mdTable {
	t := &mdTable{header: true}
	for _, a := range n.Alignments {
		switch a {
		case extast.AlignLeft:
			t.aligns = append(t.aligns, "l")
		case extast.AlignCenter:
			t.aligns = append(t.aligns, "c")
		case extast.AlignRight:
			t.aligns = append(t.aligns, "r")
		default:
			t.aligns = append(t.aligns, "")
		}
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch row := c.(type) {
		case *extast.TableHeader, *extast.TableRow:
			var cells []string
			for cc := row.FirstChild(); cc != nil; cc = cc.NextSibling() {
				if cell, ok := cc.(*extast.TableCell); ok {
					spans := walkInline(cell, src, w, inlineCtx{})
					cells = append(cells, spansPlain(spans))
				}
			}
			t.rows = append(t.rows, cells)
		}
	}
	return t
}

// codeText returns a code block's raw text (without the fence), lines joined.
func codeText(n ast.Node, src []byte) string {
	var b strings.Builder
	for i := 0; i < n.Lines().Len(); i++ {
		line := n.Lines().At(i)
		b.Write(line.Value(src))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// inlineCtx is the inherited inline style while walking a node tree.
type inlineCtx struct {
	bold, italic, strike bool
	link                 string
}

// walkInline converts a node's inline children to spans, applying the
// inherited style context. Emphasis nests; code spans and links carry their
// own meaning; images and raw HTML are counted as warnings. Link destinations
// pass through the scheme allowlist (sanitizeLinkDest), so a disallowed
// destination leaves plain text and a warning instead of a clickable target.
func walkInline(n ast.Node, src []byte, w *mdWarnings, ctx inlineCtx) []span {
	var out []span
	emit := func(s span) {
		s.bold = s.bold || ctx.bold
		s.italic = s.italic || ctx.italic
		s.strike = s.strike || ctx.strike
		if s.link == "" {
			s.link = ctx.link
		}
		out = append(out, s)
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch node := c.(type) {
		case *ast.Text:
			emit(span{text: string(node.Segment.Value(src))})
			if node.SoftLineBreak() || node.HardLineBreak() {
				emit(span{text: "\n"})
			}
		case *ast.String:
			emit(span{text: string(node.Value)})
		case *ast.CodeSpan:
			var b strings.Builder
			for cc := node.FirstChild(); cc != nil; cc = cc.NextSibling() {
				if t, ok := cc.(*ast.Text); ok {
					b.Write(t.Segment.Value(src))
				}
			}
			emit(span{text: b.String(), code: true})
		case *ast.Emphasis:
			child := ctx
			if node.Level == 2 {
				child.bold = true
			} else {
				child.italic = true
			}
			out = append(out, walkInline(node, src, w, child)...)
		case *extast.Strikethrough:
			child := ctx
			child.strike = true
			out = append(out, walkInline(node, src, w, child)...)
		case *ast.Link:
			// Only an allowlisted destination becomes a link; anything else
			// renders as plain text and is counted in the warnings.
			child := ctx
			child.link = sanitizeLinkDest(string(node.Destination), w)
			out = append(out, walkInline(node, src, w, child)...)
		case *ast.AutoLink:
			dest := string(node.URL(src))
			if node.AutoLinkType == ast.AutoLinkEmail {
				// An email autolink is a mailto link by definition.
				dest = "mailto:" + string(node.Label(src))
			}
			emit(span{text: string(node.Label(src)), link: sanitizeLinkDest(dest, w)})
		case *ast.Image:
			w.images++
			// Keep the alt text as plain text so nothing is lost.
			out = append(out, walkInline(node, src, w, ctx)...)
		case *extast.TaskCheckBox:
			// Rendered by the list walk, not inline.
		case *ast.RawHTML:
			w.html++
		default:
			if c.HasChildren() {
				out = append(out, walkInline(c, src, w, ctx)...)
			}
		}
	}
	return mergeSpans(out)
}

// mergeSpans joins adjacent spans with identical styling.
func mergeSpans(in []span) []span {
	var out []span
	for _, s := range in {
		if s.text == "" {
			continue
		}
		if len(out) > 0 {
			last := &out[len(out)-1]
			if last.bold == s.bold && last.italic == s.italic && last.code == s.code && last.strike == s.strike && last.link == s.link {
				last.text += s.text
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// parseInline parses a plain string (a presentation block's text) for inline
// Markdown, keeping line breaks as literal "\n" spans. Unknown structure is
// kept as text; nothing is dropped.
func parseInline(s string) []span {
	src := []byte(s)
	doc := mdParser.Parser().Parse(text.NewReader(src))
	w := &mdWarnings{}
	var out []span
	for c := doc.FirstChild(); c != nil; c = c.NextSibling() {
		if len(out) > 0 {
			out = append(out, span{text: "\n"})
		}
		out = append(out, walkInline(c, src, w, inlineCtx{})...)
	}
	return mergeSpans(out)
}

// spansPlain renders spans as plain text; links become "text (url)".
func spansPlain(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		if s.link != "" && s.link != s.text {
			b.WriteString(s.text)
			b.WriteString(" (")
			b.WriteString(s.link)
			b.WriteString(")")
		} else {
			b.WriteString(s.text)
		}
	}
	return b.String()
}

// spanText returns the plain text of spans, keeping links as their text only.
func spanText(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.text)
	}
	return b.String()
}

// plainSpan wraps text as a single unstyled span.
func plainSpan(text string) []span {
	return []span{{text: text}}
}

// textBlocks splits plain text into paragraph blocks on blank lines, for the
// text-input projections that have no Markdown structure.
func textBlocks(content string) []mdBlock {
	var blocks []mdBlock
	for _, para := range strings.Split(content, "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		blocks = append(blocks, mdBlock{kind: "para", spans: plainSpan(para)})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, mdBlock{kind: "para", spans: plainSpan(content)})
	}
	return blocks
}

// tableCols returns the widest row's column count.
func tableCols(rows [][]string) int {
	cols := 0
	for _, row := range rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	return cols
}

// blockText returns a block's plain text, for projections that hand blocks to
// the presentation model as text.
func blockText(b mdBlock) string {
	switch b.kind {
	case "heading", "para":
		return spansPlain(b.spans)
	}
	return ""
}

// blockHasText reports whether a block carries any non-space text.
func blockHasText(b mdBlock) bool {
	switch b.kind {
	case "heading", "para":
		return strings.TrimSpace(spansPlain(b.spans)) != ""
	case "list":
		for _, line := range listFlat(b.list) {
			if strings.TrimSpace(spansPlain(line.spans)) != "" {
				return true
			}
		}
	case "table":
		for _, row := range b.table.rows {
			for _, c := range row {
				if strings.TrimSpace(c) != "" {
					return true
				}
			}
		}
	case "code":
		return strings.TrimSpace(spansPlain(b.spans)) != ""
	case "quote":
		for _, child := range b.blocks {
			if blockHasText(child) {
				return true
			}
		}
	}
	return false
}

// listFlat flattens a list into display lines: ordered lists number from the
// start, task items carry a checkbox glyph, nested lists indent. The prefix
// is separate from the spans so DOCX and PPTX can use real list numbering
// instead of literal prefix text. Each line's depth is the list's own capped
// nesting level.
func listFlat(l *mdList) []mdListLine {
	var out []mdListLine
	n := l.start
	if n == 0 {
		n = 1
	}
	for _, item := range l.items {
		line := mdListLine{spans: item.spans, depth: l.depth, task: item.task, ordered: l.ordered, num: n}
		if !l.ordered {
			line.num = 0
		} else {
			n++
		}
		out = append(out, line)
		if item.children != nil {
			out = append(out, listFlat(item.children)...)
		}
	}
	return out
}

// mdListLine is one rendered list line.
type mdListLine struct {
	spans   []span
	depth   int
	task    *bool // task checkbox, when the item is one
	ordered bool  // the list is ordered
	num     int   // this item's number in an ordered list
}

// prefix returns the literal prefix a text format would show for the line.
func (l mdListLine) prefix() string {
	if l.task != nil {
		if *l.task {
			return "☒ "
		}
		return "☐ "
	}
	if l.ordered {
		return strconv.Itoa(l.num) + ". "
	}
	return "- "
}

// spansToMarkdown re-emits spans as Markdown inline markup, so a projection
// that goes through text (a narrative projected to slides) keeps its styling.
func spansToMarkdown(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		t := s.text
		if s.code {
			t = "`" + t + "`"
		}
		if s.bold && s.italic {
			t = "***" + t + "***"
		} else if s.bold {
			t = "**" + t + "**"
		} else if s.italic {
			t = "*" + t + "*"
		}
		if s.strike {
			t = "~~" + t + "~~"
		}
		if s.link != "" {
			t = "[" + t + "](" + s.link + ")"
		}
		b.WriteString(t)
	}
	return b.String()
}

// firstChildOf returns the first direct child of n for which match holds.
func firstChildOf(n ast.Node, match func(ast.Node) bool) ast.Node {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if match(c) {
			return c
		}
	}
	return nil
}
