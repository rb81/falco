// Tests for the spreadsheet string-table reader: the expanded-byte cap and the
// shared-string entry-count cap, which together stop a small archive from
// expanding into a huge in-memory table of tiny entries.
package docconv

import (
	"archive/zip"
	"bytes"
	"context"
	"strings"
	"testing"
)

// zipWithOnePart writes a ZIP holding one stored (uncompressed) part.
func zipWithOnePart(name, content string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: name, Method: zip.Store}
	w, err := zw.CreateHeader(h)
	if err != nil {
		panic(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// TestSharedStringsEntryCap checks that a string table with more tiny entries
// than the entry cap is cut (and marked truncated) even though its total text
// stays far under the byte cap: each entry still costs a slot in the table.
func TestSharedStringsEntryCap(t *testing.T) {
	const sNSLocal = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
	var x strings.Builder
	x.WriteString(`<sst ` + sNSLocal + `>`)
	for i := 0; i < maxSharedEntries+1; i++ {
		x.WriteString("<si><t>a</t></si>")
	}
	x.WriteString(`</sst>`)
	a, err := openArchive(zipWithOnePart("xl/sharedStrings.xml", x.String()))
	if err != nil {
		t.Fatal(err)
	}
	out, err := sharedStrings(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if !a.truncate {
		t.Fatal("the entry-count cap did not mark the result truncated")
	}
	// Indexes stay aligned: every entry still has a slot, the ones past the
	// cap are just empty.
	if len(out) != maxSharedEntries+1 {
		t.Fatalf("table has %d entries, want %d (placeholders keep cell indexes aligned)", len(out), maxSharedEntries+1)
	}
	if out[maxSharedEntries-1] != "a" {
		t.Fatal("entry under the cap was emptied")
	}
	if out[maxSharedEntries] != "" {
		t.Fatal("entry past the cap is not empty")
	}
}

// TestSharedStringsSmallTableUntouched checks that an ordinary string table
// passes through whole and is not marked truncated.
func TestSharedStringsSmallTableUntouched(t *testing.T) {
	const sNSLocal = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
	x := `<sst ` + sNSLocal + `><si><t>total</t></si><si><r><t>sec</t></r><r><t>ond</t></r></si></sst>`
	a, err := openArchive(zipWithOnePart("xl/sharedStrings.xml", x))
	if err != nil {
		t.Fatal(err)
	}
	out, err := sharedStrings(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if a.truncate {
		t.Fatal("small table marked truncated")
	}
	if len(out) != 2 || out[0] != "total" || out[1] != "second" {
		t.Fatalf("table changed: %#v", out)
	}
}
