// Tests for inline span parsing and the formatting the generators render:
// styled runs in DOCX and PPTX XML, and markers stripped from PDF text.
package documents

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"

	"falco/internal/docconv"
)

func TestParseInline(t *testing.T) {
	cases := []struct {
		in   string
		want []span
	}{
		{"plain", []span{{text: "plain"}}},
		{"**bold**", []span{{text: "bold", bold: true}}},
		{"*italic*", []span{{text: "italic", italic: true}}},
		{"***both***", []span{{text: "both", bold: true, italic: true}}},
		{"`code`", []span{{text: "code", code: true}}},
		{"__bold__ and _it_", []span{{text: "bold", bold: true}, {text: " and "}, {text: "it", italic: true}}},
		{"a **b** c", []span{{text: "a "}, {text: "b", bold: true}, {text: " c"}}},
		{"unmatched **marker", []span{{text: "unmatched **marker"}}},
		{"empty **** span", []span{{text: "empty **** span"}}},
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

// readZipPart returns the content of one part of a generated Office package.
func readZipPart(t *testing.T, data []byte, name string) string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range reader.File {
		if file.Name == name {
			rc, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			content, err := io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
			return string(content)
		}
	}
	t.Fatalf("part %s not found", name)
	return ""
}

func TestDOCXInlineFormatting(t *testing.T) {
	md := "# Head **bold**\n\npara with *italic* and `code` and **bold**.\n"
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatDOCX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	doc := readZipPart(t, res.Bytes, "word/document.xml")
	for _, want := range []string{"<w:b/>", "<w:i/>", "Consolas"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("DOCX missing %q:\n%s", want, doc)
		}
	}
	// Markers are consumed by the runs, not left in the text.
	if strings.Contains(doc, "**bold**") || strings.Contains(doc, "*italic*") {
		t.Fatalf("markers left in DOCX text:\n%s", doc)
	}
	// The round-trip still extracts the words.
	text := roundTrip(t, res.Bytes, docconv.DOCX)
	if !strings.Contains(text, "bold") || !strings.Contains(text, "italic") {
		t.Fatalf("DOCX round-trip missing words: %q", text)
	}
}

func TestPPTXInlineFormatting(t *testing.T) {
	md := "# Deck **one**\n\npara with *italic* text.\n\n- bullet `code`\n"
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatPPTX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	slide := readZipPart(t, res.Bytes, "ppt/slides/slide1.xml")
	for _, want := range []string{`b="1"`, `i="1"`, "Consolas", "buChar"} {
		if !strings.Contains(slide, want) {
			t.Fatalf("PPTX slide missing %q:\n%s", want, slide)
		}
	}
	if strings.Contains(slide, "**one**") {
		t.Fatalf("markers left in PPTX text:\n%s", slide)
	}
}

func TestPDFInlineFormatting(t *testing.T) {
	// Rendered PDF text carries the words without markers.
	md := "# Title\n\npara with **bold** and `code`.\n"
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := roundTrip(t, res.Bytes, docconv.PDF)
	if !strings.Contains(text, "bold") || !strings.Contains(text, "code") {
		t.Fatalf("PDF text missing words: %q", text)
	}
	if strings.Contains(text, "**") || strings.Contains(text, "`") {
		t.Fatalf("markers left in PDF text: %q", text)
	}
	// The styled fonts are embedded: fpdf names them utf8<family><style>.
	for _, want := range []string{"utf8dejavuB", "utf8dejavuI", "utf8dejavumono", "FontFile2"} {
		if !bytes.Contains(res.Bytes, []byte(want)) {
			t.Fatalf("embedded font %q missing from PDF resources", want)
		}
	}
}
