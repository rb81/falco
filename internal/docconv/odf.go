// This file reads OpenDocument files (odt, ods, odp). Only content.xml is
// read, for the paragraphs, headings, tables, sheets and slides. Scripts,
// styles, embedded objects and links are ignored. Repeat counts on cells and
// rows are not expanded, so a sheet that claims a million blank rows costs
// nothing. Elements are matched by local name.
package docconv

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"strconv"
)

// odf writes the text of an OpenDocument file. It returns the number of
// sheets (ods) or slides (odp), and 0 for text documents.
func odf(ctx context.Context, a *archive, format Format, out *sink) (int, error) {
	if a.has("META-INF/manifest.xml") {
		m, err := a.readAll("META-INF/manifest.xml")
		if err != nil {
			return 0, err
		}
		if bytes.Contains(m, []byte("encryption-data")) {
			return 0, ErrEncrypted
		}
	}
	if !a.has("content.xml") {
		return 0, ErrBad
	}
	r, err := a.open("content.xml")
	if err != nil {
		return 0, err
	}
	b := &blocks{out: out}
	units, tableDepth := 0, 0
	inTextRun := false
	err = walkXML(ctx, r, func(tok xml.Token, _ int) error {
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "h":
				level, _ := strconv.Atoi(attr(t, "outline-level"))
				b.startPara("")
				b.setHeading(level)
				inTextRun = true
			case "p":
				b.startPara("")
				inTextRun = true
			case "tab":
				b.text("\t")
			case "s", "line-break":
				b.text(" ")
			case "table":
				if tableDepth == 0 && format == ODS {
					units++
					if units > maxUnits {
						out.truncated = true
						return errFull
					}
					if err := out.write(fmt.Sprintf("--- sheet %s ---\n", cleanName(attr(t, "name")))); err != nil {
						return err
					}
				}
				tableDepth++
			case "page":
				if format == ODP {
					units++
					if units > maxUnits {
						out.truncated = true
						return errFull
					}
					return out.write(fmt.Sprintf("--- slide %d ---\n", units))
				}
			case "table-cell":
				b.startCell()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "h", "p":
				err := b.endPara()
				inTextRun = b.paraDepth > 0
				return err
			case "table":
				if tableDepth > 0 {
					tableDepth--
				}
			case "table-cell":
				b.endCell()
			case "table-row":
				return b.endRow()
			}
		case xml.CharData:
			if inTextRun {
				b.text(string(t))
			}
		}
		return nil
	})
	return units, err
}
