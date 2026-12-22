// This file reads Microsoft Office files (docx, xlsx, pptx). Only the main
// text parts are read: the document body, the sheet cells and the slide text.
// Headers, footers, comments, notes, macros, images and embedded objects are
// ignored. Elements are matched by local name, which is enough for these
// fixed formats.
package docconv

import (
	"context"
	"encoding/xml"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// headingStyle matches Word's built-in heading styles ("Heading1", "heading 2").
var headingStyle = regexp.MustCompile(`(?i)^heading\s*([1-6])$`)

// docx writes the body of a Word document: paragraphs as lines, headings with
// "#" marks, tables as rows of " | " separated cells.
func docx(ctx context.Context, a *archive, out *sink) error {
	r, err := a.open("word/document.xml")
	if err != nil {
		return err
	}
	b := &blocks{out: out}
	inText := false
	return walkXML(ctx, r, func(tok xml.Token, _ int) error {
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				b.startPara("")
			case "pStyle":
				if m := headingStyle.FindStringSubmatch(attr(t, "val")); m != nil {
					level, _ := strconv.Atoi(m[1])
					b.setHeading(level)
				} else if strings.EqualFold(attr(t, "val"), "Title") {
					b.setHeading(1)
				}
			case "t":
				inText = true
			case "tab":
				b.text("\t")
			case "br", "cr":
				b.text(" ")
			case "tc":
				b.startCell()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				return b.endPara()
			case "tc":
				b.endCell()
			case "tr":
				return b.endRow()
			}
		case xml.CharData:
			if inText {
				b.text(string(t))
			}
		}
		return nil
	})
}

// sheetRef is one worksheet named by the workbook.
type sheetRef struct{ name, part string }

// workbookParts lists the parts that hold things in order: the sheets of a
// workbook (elem "sheet") or the slides of a presentation (elem "sldId").
// Order and names come from the main part; targets come from its relations.
func (a *archive) workbookParts(ctx context.Context, mainPart, relsPart, base, elem string) ([]sheetRef, error) {
	rels, err := a.relations(ctx, relsPart, base)
	if err != nil {
		return nil, err
	}
	r, err := a.open(mainPart)
	if err != nil {
		return nil, err
	}
	var refs []sheetRef
	err = walkXML(ctx, r, func(tok xml.Token, _ int) error {
		if e, ok := tok.(xml.StartElement); ok && e.Name.Local == elem {
			if part, found := rels[relID(e)]; found && len(refs) < maxUnits+1 {
				refs = append(refs, sheetRef{name: attr(e, "name"), part: part})
			}
		}
		return nil
	})
	return refs, err
}

// maxSharedEntries caps how many shared-string entries one spreadsheet may
// hold. The byte cap alone still lets millions of tiny entries through, and
// each entry costs a slot in the table, so the count itself is capped.
const maxSharedEntries = 1_000_000

// sharedStrings reads the spreadsheet's string table. Entries past the memory
// cap or the entry-count cap are left empty and the result is marked truncated.
func sharedStrings(ctx context.Context, a *archive) ([]string, error) {
	if !a.has("xl/sharedStrings.xml") {
		return nil, nil
	}
	r, err := a.open("xl/sharedStrings.xml")
	if err != nil {
		return nil, err
	}
	var (
		out        []string
		cur        strings.Builder
		inT, inRPh bool
		total      int
		entries    int
		overTheCap bool
	)
	err = walkXML(ctx, r, func(tok xml.Token, _ int) error {
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				cur.Reset()
			case "rPh": // phonetic guide text is not part of the cell value
				inRPh = true
			case "t":
				inT = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "rPh":
				inRPh = false
			case "si":
				entries++
				s := cur.String()
				if entries > maxSharedEntries || total+len(s) > maxSharedBytes {
					overTheCap = true
					s = ""
				}
				total += len(s)
				// The slot is kept even when the entry is cut, so cell
				// references still line up with the table.
				out = append(out, s)
			}
		case xml.CharData:
			if inT && !inRPh {
				if cur.Len() < maxSharedBytes {
					cur.Write(t)
				}
			}
		}
		return nil
	})
	if overTheCap {
		a.truncate = true
	}
	return out, err
}

// xlsx writes each worksheet as "--- sheet NAME ---" followed by its non-empty
// rows, cells separated by tabs. Empty cells and rows are skipped, so a sheet
// that claims a million blank rows costs nothing.
func xlsx(ctx context.Context, a *archive, out *sink) (int, error) {
	sheets, err := a.workbookParts(ctx, "xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl", "sheet")
	if err != nil {
		return 0, err
	}
	if len(sheets) == 0 {
		return 0, ErrBad
	}
	shared, err := sharedStrings(ctx, a)
	if err != nil {
		return 0, err
	}
	units := 0
	for _, sh := range sheets {
		if units == maxUnits {
			out.truncated = true
			break
		}
		units++
		if !a.has(sh.part) {
			continue
		}
		if err := out.write(fmt.Sprintf("--- sheet %s ---\n", cleanName(sh.name))); err != nil {
			return units, err
		}
		if err := sheetRows(ctx, a, sh.part, shared, out); err != nil {
			return units, err
		}
	}
	return units, nil
}

// cleanName keeps a sheet name on one line.
func cleanName(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// sheetRows writes the rows of one worksheet part.
func sheetRows(ctx context.Context, a *archive, part string, shared []string, out *sink) error {
	r, err := a.open(part)
	if err != nil {
		return err
	}
	var (
		row     []string
		kind    string
		val     strings.Builder
		collect bool
	)
	return walkXML(ctx, r, func(tok xml.Token, _ int) error {
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				row = row[:0]
			case "c":
				kind = attr(t, "t")
				val.Reset()
			case "v", "t":
				collect = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				collect = false
			case "c":
				if v := cellValue(kind, strings.TrimSpace(val.String()), shared); v != "" {
					row = append(row, v)
				}
			case "row":
				if len(row) > 0 {
					return out.write(strings.Join(row, "\t") + "\n")
				}
			}
		case xml.CharData:
			if collect {
				val.Write(t)
			}
		}
		return nil
	})
}

// cellValue turns a raw cell value into text: shared strings are looked up
// and booleans spelled out; numbers and inline strings are kept as written.
func cellValue(kind, raw string, shared []string) string {
	switch kind {
	case "s":
		i, err := strconv.Atoi(raw)
		if err != nil || i < 0 || i >= len(shared) {
			return ""
		}
		return strings.TrimSpace(shared[i])
	case "b":
		if raw == "1" {
			return "TRUE"
		}
		return "FALSE"
	}
	return raw
}

// pptx writes each slide as "--- slide N ---" followed by its paragraphs.
// Slide order comes from the presentation, not from file names.
func pptx(ctx context.Context, a *archive, out *sink) (int, error) {
	slides, err := a.workbookParts(ctx, "ppt/presentation.xml", "ppt/_rels/presentation.xml.rels", "ppt", "sldId")
	if err != nil {
		return 0, err
	}
	if len(slides) == 0 {
		return 0, ErrBad
	}
	units := 0
	for _, s := range slides {
		if units == maxUnits {
			out.truncated = true
			break
		}
		units++
		if !a.has(s.part) {
			continue
		}
		if err := out.write(fmt.Sprintf("--- slide %d ---\n", units)); err != nil {
			return units, err
		}
		r, err := a.open(s.part)
		if err != nil {
			return units, err
		}
		b := &blocks{out: out}
		inText := false
		err = walkXML(ctx, r, func(tok xml.Token, _ int) error {
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "p":
					b.startPara("")
				case "t":
					inText = true
				case "br":
					b.text(" ")
				case "tc":
					b.startCell()
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "t":
					inText = false
				case "p":
					return b.endPara()
				case "tc":
					b.endCell()
				case "tr":
					return b.endRow()
				}
			case xml.CharData:
				if inText {
					b.text(string(t))
				}
			}
			return nil
		})
		if err != nil {
			return units, err
		}
	}
	return units, nil
}
