// Tests for the document converter: one case per format, then hostile files
// (zip bombs, deep nesting, truncation, wrong types, encryption, huge sheets).
package docconv

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"
	"time"
)

// convert is a test shortcut.
func convertBytes(t *testing.T, data []byte) (Result, error) {
	t.Helper()
	return Convert(context.Background(), data)
}

// TestFormats checks the text and markers each format produces.
func TestFormats(t *testing.T) {
	cases := []struct {
		name   string
		data   []byte
		format Format
		units  int
		want   []string
		not    []string
	}{
		{"txt", []byte("plain falcon notes\n"), Text, 0, []string{"plain falcon notes"}, nil},
		{"md", []byte("# Title\n\n- item\n"), Text, 0, []string{"# Title", "- item"}, nil},
		{"csv", []byte("a,b\n1,2\n"), Text, 0, []string{"a,b", "1,2"}, nil},
		{"utf8 bom", append([]byte{0xEF, 0xBB, 0xBF}, "héllo"...), Text, 0, []string{"héllo"}, []string{"\uFEFF"}},
		{"utf16", []byte{0xFF, 0xFE, 'h', 0, 'i', 0}, Text, 0, []string{"hi"}, nil},
		{"pdf", makePDF("Hello falcon", false), PDF, 1, []string{"--- page 1 ---", "Hello falcon"}, nil},
		{"docx", makeDocx(), DOCX, 0, []string{"# Plan", "Falcons\tfly & hunt", "a1 | b1", "a2 | b2"}, nil},
		{"xlsx", makeXlsx(""), XLSX, 2, []string{"--- sheet Budget ---", "total\t42", "inline\tTRUE", "--- sheet Notes ---", "second sheet"}, []string{"IGNORED"}},
		{"pptx", makePptx(), PPTX, 2, []string{"--- slide 1 ---\nfirst slide", "--- slide 2 ---\nsecond slide"}, nil},
		{"odt", makeODF(ODT), ODT, 0, []string{"## Intro", "Hello there\tfriend", "x | y"}, nil},
		{"ods", makeODF(ODS), ODS, 1, []string{"--- sheet Data ---", "cat", "dog"}, nil},
		{"odp", makeODF(ODP), ODP, 2, []string{"--- slide 1 ---\none", "--- slide 2 ---\ntwo"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := convertBytes(t, c.data)
			if err != nil {
				t.Fatal(err)
			}
			if res.Format != c.format || res.Units != c.units || res.Truncated {
				t.Fatalf("format %q units %d truncated %v", res.Format, res.Units, res.Truncated)
			}
			for _, w := range c.want {
				if !strings.Contains(res.Text, w) {
					t.Errorf("missing %q in %q", w, res.Text)
				}
			}
			for _, w := range c.not {
				if strings.Contains(res.Text, w) {
					t.Errorf("unexpected %q in %q", w, res.Text)
				}
			}
		})
	}
}

// TestTypeByBytes checks that content decides the type and unusable files
// give the right reason.
func TestTypeByBytes(t *testing.T) {
	ole := append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, make([]byte, 600)...)
	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"legacy office", ole, ErrLegacy},
		{"binary", []byte{0x7f, 'E', 'L', 'F', 0, 1, 2, 3}, ErrUnsupported},
		{"png", []byte("\x89PNG\r\n\x1a\n\x00\x00"), ErrUnsupported},
		{"plain zip", makeZip(part{"a.txt", "hi"}), ErrUnsupported},
		{"zip with wrong odf type", makeZip(part{"mimetype", "application/zip"}), ErrUnsupported},
		{"empty", nil, ErrBad},
		{"scan", makePDF("", false), ErrNoText},
		{"whitespace only", []byte("  \n\t "), ErrNoText},
		{"password pdf", makePDF("secret", true), ErrEncrypted},
	}
	for _, c := range cases {
		if _, err := convertBytes(t, c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	// A PDF is a PDF whatever it is called, and a docx renamed .pdf is a docx.
	if f, err := Detect(makeDocx()); err != nil || f != DOCX {
		t.Fatalf("docx: %q %v", f, err)
	}
	if f, err := Detect(append([]byte("junk"), makePDF("x", false)...)); err != nil || f != PDF {
		t.Fatalf("pdf with leading junk: %q %v", f, err)
	}
}

// TestDamaged checks truncated and garbled files of every container type.
func TestDamaged(t *testing.T) {
	for name, data := range map[string][]byte{
		"docx": makeDocx(), "xlsx": makeXlsx(""), "pptx": makePptx(), "odt": makeODF(ODT), "pdf": makePDF("x", false),
	} {
		if _, err := convertBytes(t, data[:len(data)/2]); err == nil {
			t.Errorf("truncated %s accepted", name)
		}
	}
	garbage := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte{0xff, '<', '<', '['}, 500)...)
	if _, err := convertBytes(t, garbage); err == nil {
		t.Error("garbled pdf accepted")
	}
	broken := makeZip(part{"word/document.xml", "<w:document><w:p><w:t>unclosed"})
	if _, err := convertBytes(t, broken); !errors.Is(err, ErrBad) {
		t.Errorf("broken xml: %v", err)
	}
	noContent := makeZip(part{"mimetype", "application/vnd.oasis.opendocument.text"})
	if _, err := convertBytes(t, noContent); !errors.Is(err, ErrBad) {
		t.Errorf("odf without content: %v", err)
	}
}

// rawEntry writes a ZIP entry with exact (possibly false) size claims.
func rawEntry(w *zip.Writer, name string, compressed []byte, claimed uint64) {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, CompressedSize64: uint64(len(compressed)), UncompressedSize64: claimed}
	h.CRC32 = crc32.ChecksumIEEE(nil)
	f, _ := w.CreateRaw(h)
	f.Write(compressed)
}

// deflated compresses n copies of b.
func deflated(b byte, n int) []byte {
	var buf bytes.Buffer
	fw, _ := flate.NewWriter(&buf, flate.BestSpeed)
	chunk := bytes.Repeat([]byte{b}, 1<<20)
	for left := n; left > 0; left -= len(chunk) {
		fw.Write(chunk[:min(left, len(chunk))])
	}
	fw.Close()
	return buf.Bytes()
}

// TestZipBombs checks both an honest and a lying archive.
func TestZipBombs(t *testing.T) {
	// The archive admits it expands to 4 GiB.
	var honest bytes.Buffer
	w := zip.NewWriter(&honest)
	rawEntry(w, "word/document.xml", []byte{3, 0}, 4<<30)
	w.Close()
	if _, err := convertBytes(t, honest.Bytes()); !errors.Is(err, ErrTooComplex) {
		t.Errorf("declared bomb: %v", err)
	}

	// The archive claims 1 KiB but really expands past the part cap.
	var lying bytes.Buffer
	w = zip.NewWriter(&lying)
	rawEntry(w, "word/document.xml", deflated(' ', maxPartBytes+(8<<20)), 1024)
	w.Close()
	start := time.Now()
	// The ZIP reader itself stops a lying entry; our cap is the second guard.
	if _, err := convertBytes(t, lying.Bytes()); !errors.Is(err, ErrTooComplex) && !errors.Is(err, ErrBad) {
		t.Errorf("lying bomb: %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Error("bomb took too long")
	}

	// Too many entries.
	var many bytes.Buffer
	w = zip.NewWriter(&many)
	w.Create("word/document.xml")
	for i := 0; i < maxEntries+1; i++ {
		w.Create(fmt.Sprintf("f%d", i))
	}
	w.Close()
	if _, err := convertBytes(t, many.Bytes()); !errors.Is(err, ErrTooComplex) {
		t.Errorf("many entries: %v", err)
	}
	if _, err := convertBytes(t, make([]byte, MaxInputBytes+1)); !errors.Is(err, ErrTooComplex) {
		t.Errorf("oversize input: %v", err)
	}
}

// TestHostileXML checks nesting, entity tricks and encrypted parts.
func TestHostileXML(t *testing.T) {
	deep := strings.Repeat("<a>", 10000) + "x" + strings.Repeat("</a>", 10000)
	if _, err := convertBytes(t, makeZip(part{"word/document.xml", "<w:document " + wNS + ">" + deep + "</w:document>"})); !errors.Is(err, ErrTooComplex) {
		t.Errorf("deep nesting: %v", err)
	}
	laughs := `<?xml version="1.0"?><!DOCTYPE d [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;">]><w:document ` + wNS + `><w:body><w:p><w:r><w:t>&b;</w:t></w:r></w:p></w:body></w:document>`
	res, err := convertBytes(t, makeZip(part{"word/document.xml", laughs}))
	if err == nil && strings.Contains(res.Text, "aaaa") {
		t.Error("entity expanded")
	}
	enc := makeZip(
		part{"mimetype", "application/vnd.oasis.opendocument.text"},
		part{"META-INF/manifest.xml", `<manifest><file-entry><encryption-data/></file-entry></manifest>`},
		part{"content.xml", `<office:document-content ` + oNS + `/>`},
	)
	if _, err := convertBytes(t, enc); !errors.Is(err, ErrEncrypted) {
		t.Errorf("encrypted odf: %v", err)
	}
}

// TestHugeSheets checks that big or empty-heavy sheets stay cheap and cut.
func TestHugeSheets(t *testing.T) {
	var rows strings.Builder
	rows.WriteString("<sheetData>")
	for i := 0; i < 300000; i++ {
		fmt.Fprintf(&rows, `<row><c t="inlineStr"><is><t>row number %d with some padding text</t></is></c></row>`, i)
	}
	rows.WriteString("</sheetData>")
	res, err := convertBytes(t, makeXlsx(rows.String()))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Text) > MaxTextBytes {
		t.Fatalf("truncated %v size %d", res.Truncated, len(res.Text))
	}
	if !strings.Contains(res.Text, "--- sheet Budget ---") || strings.Contains(res.Text, "Notes") {
		t.Error("cut text should hold the first sheet only")
	}

	// A million empty rows produce no text and no work for the output.
	empty := "<sheetData>" + strings.Repeat(`<row><c/></row>`, 200000) + `<row><c t="inlineStr"><is><t>last</t></is></c></row></sheetData>`
	res, err = convertBytes(t, makeXlsx(empty))
	if err != nil || !strings.Contains(res.Text, "last") {
		t.Fatalf("sparse sheet: %v", err)
	}
	big := bytes.Repeat([]byte("word "), MaxTextBytes) // 10 MB of text
	if res, err = convertBytes(t, big); err != nil || !res.Truncated || len(res.Text) != MaxTextBytes {
		t.Fatalf("long text: %v %d", err, len(res.Text))
	}
}

// TestCancelled checks that a cancelled context ends the conversion.
func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Convert(ctx, makeDocx()); err == nil {
		t.Fatal("cancelled conversion succeeded")
	}
}

// TestParseSlotsBound checks that a converter whose parser slots are all held
// (by parsers stuck past their time limit) refuses more work at the time
// limit instead of starting another goroutine.
func TestParseSlotsBound(t *testing.T) {
	for i := 0; i < maxConcurrentParses; i++ {
		parseSlots <- struct{}{}
	}
	defer func() {
		for i := 0; i < maxConcurrentParses; i++ {
			<-parseSlots
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Convert(ctx, makeDocx()); !errors.Is(err, ErrTooComplex) {
		t.Fatalf("conversion with all parser slots busy: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("busy converter did not give up in time")
	}
}

// TestParseSlotReleased checks that a finished conversion frees its parser
// slot, so normal work is never blocked by earlier conversions.
func TestParseSlotReleased(t *testing.T) {
	for i := 0; i < maxConcurrentParses+1; i++ {
		if _, err := convertBytes(t, makeDocx()); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(parseSlots) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(parseSlots) != 0 {
		t.Fatal("parser slot kept after a finished conversion")
	}
}
