// Tests for the goldmark-based Markdown parsing: block kinds, list variants
// (ordered, nested, task), quotes, code blocks, rules, table alignment, and
// inline spans including links, strikethrough and nested emphasis.
package documents

import (
	"strings"
	"testing"
)

func TestParseMarkdownBlocks(t *testing.T) {
	md := "# H1\n\n## H2\n\npara one\n\n- a\n- b\n  - nested\n\n3. three\n4. four\n\n- [ ] open\n- [x] shut\n\n> quoted\n\n```go\ncode()\n```\n\n---\n\n| L | C | R |\n| :-- | :-: | --: |\n| 1 | 2 | 3 |\n"
	blocks, warnings := parseMarkdown(md)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	var kinds []string
	for _, b := range blocks {
		kinds = append(kinds, b.kind)
	}
	want := []string{"heading", "heading", "para", "list", "list", "list", "quote", "code", "hr", "table"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if blocks[0].level != 1 || blocks[1].level != 2 {
		t.Errorf("heading levels: %d %d", blocks[0].level, blocks[1].level)
	}
	// Unordered list with a nested item.
	l := blocks[3].list
	if l.ordered || len(l.items) != 2 || l.items[1].children == nil || len(l.items[1].children.items) != 1 {
		t.Errorf("unordered list wrong: %+v", l)
	}
	// Ordered list starting at 3.
	ol := blocks[4].list
	if !ol.ordered || ol.start != 3 || len(ol.items) != 2 {
		t.Errorf("ordered list wrong: %+v", ol)
	}
	// Task list.
	tl := blocks[5].list
	if tl.items[0].task == nil || *tl.items[0].task || tl.items[1].task == nil || !*tl.items[1].task {
		t.Errorf("task list wrong: %+v", tl.items)
	}
	if blocks[6].blocks[0].kind != "para" {
		t.Errorf("quote child wrong: %+v", blocks[6].blocks)
	}
	if blocks[7].lang != "go" || spanText(blocks[7].spans) != "code()" || !blocks[7].spans[0].code {
		t.Errorf("code block wrong: %+v", blocks[7])
	}
	// Table alignment: l, c, r.
	tb := blocks[9].table
	if !tb.header || len(tb.aligns) != 3 || tb.aligns[0] != "l" || tb.aligns[1] != "c" || tb.aligns[2] != "r" {
		t.Errorf("table wrong: %+v", tb)
	}
	if len(tb.rows) != 2 || tb.rows[1][2] != "3" {
		t.Errorf("table rows wrong: %v", tb.rows)
	}
}

func TestParseMarkdownWarnings(t *testing.T) {
	md := "text with ![alt](img.png) and <b>html</b>\n\n<div>block</div>\n"
	_, warnings := parseMarkdown(md)
	if len(warnings) != 2 {
		t.Fatalf("want 2 warnings, got %v", warnings)
	}
	joined := strings.Join(warnings, "; ")
	if !strings.Contains(joined, "image") || !strings.Contains(joined, "HTML") {
		t.Fatalf("warnings should name images and HTML: %v", warnings)
	}
	// The image's alt text is kept as text.
	blocks, _ := parseMarkdown(md)
	if !strings.Contains(spansPlain(blocks[0].spans), "alt") {
		t.Errorf("alt text lost: %q", spansPlain(blocks[0].spans))
	}
}

func TestParseInlineExtended(t *testing.T) {
	cases := []struct {
		in   string
		want []span
	}{
		{"~~gone~~", []span{{text: "gone", strike: true}}},
		{"[text](https://x.example)", []span{{text: "text", link: "https://x.example"}}},
		{"see https://x.example now", []span{{text: "see "}, {text: "https://x.example", link: "https://x.example"}, {text: " now"}}},
		{"**bold *both***", []span{{text: "bold ", bold: true}, {text: "both", bold: true, italic: true}}},
		{"unmatched [link", []span{{text: "unmatched [link"}}},
		{"a\nb", []span{{text: "a\nb"}}}, // soft break kept, spans merged
	}
	for _, tc := range cases {
		got := parseInline(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("parseInline(%q) = %+v, want %+v", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("parseInline(%q)[%d] = %+v, want %+v", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

func TestSpansToMarkdownRoundTrip(t *testing.T) {
	in := "a **b** *c* `d` ~~e~~ [f](https://x)"
	spans := parseInline(in)
	out := spansToMarkdown(spans)
	got := parseInline(out)
	if len(got) != len(spans) {
		t.Fatalf("round trip changed span count: %q -> %+v (from %+v)", out, got, spans)
	}
	for i := range got {
		if got[i] != spans[i] {
			t.Errorf("round trip span %d: %+v, want %+v", i, got[i], spans[i])
		}
	}
}

func TestListFlatPrefixes(t *testing.T) {
	blocks, _ := parseMarkdown("- a\n- b\n\n1. x\n2. y\n\n- [x] done\n")
	var lines []mdListLine
	for _, b := range blocks {
		if b.kind == "list" {
			lines = append(lines, listFlat(b.list)...)
		}
	}
	if len(lines) != 5 {
		t.Fatalf("lines: %+v", lines)
	}
	if lines[0].prefix() != "- " || lines[2].prefix() != "1. " || lines[3].prefix() != "2. " || lines[4].prefix() != "☒ " {
		t.Errorf("prefixes: %q %q %q %q", lines[0].prefix(), lines[2].prefix(), lines[3].prefix(), lines[4].prefix())
	}
}

// TestParseMarkdownLinkAllowlist checks that only http, https and mailto link
// destinations survive parsing: anything else (javascript:, data:, file:,
// tab-obfuscated schemes, protocol-relative or relative URLs) renders as
// plain text and is counted in the parse warnings.
func TestParseMarkdownLinkAllowlist(t *testing.T) {
	md := "[ok](https://example.com) [mail](mailto:a@b.c) [js](javascript:alert(1)) " +
		"[data](data:text/html,<b>) [file](file:///etc/passwd) [tab](<java\tscript:alert(1)>) " +
		"[proto](//evil.com) [rel](/local) <https://auto.example> <a@b.com>"
	blocks, warnings := parseMarkdown(md)
	if len(blocks) != 1 {
		t.Fatalf("blocks: %d", len(blocks))
	}
	var links []string
	for _, s := range blocks[0].spans {
		if s.link != "" {
			links = append(links, s.link)
		}
	}
	want := []string{"https://example.com", "mailto:a@b.c", "https://auto.example", "mailto:a@b.com"}
	if strings.Join(links, ",") != strings.Join(want, ",") {
		t.Fatalf("kept links = %v, want %v", links, want)
	}
	// Dropped destinations render as plain text: no scheme survives in the text.
	plain := spansPlain(blocks[0].spans)
	for _, bad := range []string{"javascript", "data:", "file:", "evil.com", "/local"} {
		if strings.Contains(plain, bad) {
			t.Errorf("dropped destination %q leaked into text: %q", bad, plain)
		}
	}
	// The drop is counted and named in the warnings.
	if len(warnings) != 1 || !strings.Contains(warnings[0], "6 links") || !strings.Contains(warnings[0], "plain text") {
		t.Fatalf("warnings = %v, want one warning naming 6 dropped links", warnings)
	}
}

// TestParseMarkdownListDepthCap checks that list nesting is capped at
// maxListDepth: deeper levels flatten to the cap (items are kept, not
// dropped) so emitted list levels stay bounded.
func TestParseMarkdownListDepthCap(t *testing.T) {
	deep := strings.Repeat("- ", 3000) + "x"
	blocks, _ := parseMarkdown(deep)
	if len(blocks) != 1 || blocks[0].kind != "list" {
		t.Fatalf("blocks: %+v", blocks)
	}
	lines := listFlat(blocks[0].list)
	if len(lines) != 3000 {
		t.Fatalf("flattened list should keep every item, got %d lines", len(lines))
	}
	max := 0
	for _, line := range lines {
		if line.depth > max {
			max = line.depth
		}
	}
	if max != maxListDepth-1 {
		t.Fatalf("max depth = %d, want the cap %d", max, maxListDepth-1)
	}
	if spanText(lines[len(lines)-1].spans) != "x" {
		t.Fatalf("innermost item text lost: %q", spanText(lines[len(lines)-1].spans))
	}
	// A moderately nested list keeps every level up to the cap.
	md := strings.Repeat("- ", maxListDepth+3) + "y"
	blocks, _ = parseMarkdown(md)
	max = 0
	for _, line := range listFlat(blocks[0].list) {
		if line.depth > max {
			max = line.depth
		}
	}
	if max != maxListDepth-1 {
		t.Fatalf("max depth = %d, want %d", max, maxListDepth-1)
	}
}
