// This file holds what the ZIP-based formats (docx, xlsx, pptx, odt, ods, odp)
// share: recognising the type from the archive's parts, reading a part with
// hard size caps, and walking XML with depth and token caps. Nothing is
// written to disk and no entry name is ever used as a path.
package docconv

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strings"
)

// archive is an opened ZIP file with a shared budget for expanded bytes.
type archive struct {
	files    map[string]*zip.File
	budget   int64
	truncate bool // set when a soft cap (such as shared strings) cut data
}

// openArchive opens a ZIP held in memory and refuses archives with too many
// entries, entries that claim a huge total size, or encrypted entries.
func openArchive(data []byte) (*archive, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, ErrBad
	}
	if len(zr.File) > maxEntries {
		return nil, ErrTooComplex
	}
	a := &archive{files: make(map[string]*zip.File, len(zr.File)), budget: maxExpandedBytes}
	var declared uint64
	for _, f := range zr.File {
		declared += f.UncompressedSize64
		if declared > maxDeclaredBytes {
			return nil, ErrTooComplex
		}
		if f.Flags&1 != 0 {
			return nil, ErrEncrypted
		}
		if _, dup := a.files[f.Name]; !dup {
			a.files[f.Name] = f
		}
	}
	return a, nil
}

// has reports whether the archive lists a part.
func (a *archive) has(name string) bool { _, ok := a.files[name]; return ok }

// open returns a reader of one part. The part is cut off, with ErrTooComplex,
// when it expands beyond the part cap or the archive's remaining budget; the
// sizes the archive declares are not trusted.
func (a *archive) open(name string) (io.Reader, error) {
	f, ok := a.files[name]
	if !ok {
		return nil, ErrBad
	}
	if f.UncompressedSize64 > maxPartBytes {
		return nil, ErrTooComplex
	}
	rc, err := f.Open()
	if err != nil {
		return nil, ErrBad
	}
	return &capped{rc: rc, a: a, left: maxPartBytes}, nil
}

// readAll reads a small part fully (within the caps).
func (a *archive) readAll(name string) ([]byte, error) {
	r, err := a.open(name)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, wrapBad(err)
	}
	return b, nil
}

// capped limits a part's expanded bytes and charges them to the archive.
type capped struct {
	rc   io.ReadCloser
	a    *archive
	left int64
}

// Read passes bytes on until a cap is hit, then fails with ErrTooComplex.
func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 || c.a.budget <= 0 {
		return 0, ErrTooComplex
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.rc.Read(p)
	c.left -= int64(n)
	c.a.budget -= int64(n)
	if err != nil && err != io.EOF {
		return n, ErrBad
	}
	return n, err
}

// odfTypes maps the mimetype entry of an OpenDocument file to its format.
var odfTypes = map[string]Format{
	"application/vnd.oasis.opendocument.text":         ODT,
	"application/vnd.oasis.opendocument.spreadsheet":  ODS,
	"application/vnd.oasis.opendocument.presentation": ODP,
}

// detectZip tells docx, xlsx, pptx and OpenDocument files from any other ZIP
// by the parts they must contain, not by a name.
func detectZip(data []byte) (Format, error) {
	a, err := openArchive(data)
	if err != nil {
		return "", err
	}
	switch {
	case a.has("word/document.xml"):
		return DOCX, nil
	case a.has("xl/workbook.xml"):
		return XLSX, nil
	case a.has("ppt/presentation.xml"):
		return PPTX, nil
	case a.has("mimetype"):
		mt, err := a.readAll("mimetype")
		if err == nil {
			if f, ok := odfTypes[strings.TrimSpace(string(mt[:min(len(mt), 128)]))]; ok {
				return f, nil
			}
		}
	}
	return "", ErrUnsupported
}

// convertZip opens the archive again (it is cheap) and dispatches by format.
func convertZip(ctx context.Context, format Format, data []byte) (Result, error) {
	a, err := openArchive(data)
	if err != nil {
		return Result{}, err
	}
	out := &sink{limit: MaxTextBytes}
	var units int
	switch format {
	case DOCX:
		err = docx(ctx, a, out)
	case XLSX:
		units, err = xlsx(ctx, a, out)
	case PPTX:
		units, err = pptx(ctx, a, out)
	default:
		units, err = odf(ctx, a, format, out)
	}
	if err != nil && !errors.Is(err, errFull) {
		return Result{}, wrapBad(err)
	}
	return Result{Text: out.b.String(), Units: units, Truncated: out.truncated || a.truncate}, nil
}

// walkXML reads XML tokens and calls fn for each. depth is the element depth
// after a start tag and before an end tag. The walk fails with ErrTooComplex
// when the nesting or the token count passes its cap and with the context's
// error when it ends. Entities other than the five standard ones are errors,
// so nothing can expand.
func walkXML(ctx context.Context, r io.Reader, fn func(tok xml.Token, depth int) error) error {
	d := xml.NewDecoder(r)
	d.Strict = true
	depth := 0
	for n := 0; ; n++ {
		if n > maxTokens {
			return ErrTooComplex
		}
		if n&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return wrapBad(err)
		}
		switch tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return ErrTooComplex
			}
		}
		if err := fn(tok, depth); err != nil {
			return err
		}
		if _, ok := tok.(xml.EndElement); ok {
			depth--
		}
	}
}

// attr returns the value of an attribute by local name, or "".
func attr(e xml.StartElement, local string) string {
	for _, a := range e.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// relID returns the relationship id an element points to (its r:id
// attribute), or "". It is matched by namespace so a plain "id" is not taken.
func relID(e xml.StartElement) string {
	for _, a := range e.Attr {
		if a.Name.Local == "id" && strings.HasSuffix(a.Name.Space, "/relationships") {
			return a.Value
		}
	}
	return ""
}

// relations reads a .rels part into a map from relationship id to the target
// part's path inside the archive. base is the folder the targets are relative
// to (for example "xl"). A missing part gives an empty map.
func (a *archive) relations(ctx context.Context, relsPart, base string) (map[string]string, error) {
	out := map[string]string{}
	if !a.has(relsPart) {
		return out, nil
	}
	r, err := a.open(relsPart)
	if err != nil {
		return nil, err
	}
	err = walkXML(ctx, r, func(tok xml.Token, _ int) error {
		if e, ok := tok.(xml.StartElement); ok && e.Name.Local == "Relationship" {
			target := attr(e, "Target")
			if strings.HasPrefix(target, "/") {
				target = path.Clean(strings.TrimPrefix(target, "/"))
			} else {
				target = path.Clean(path.Join(base, target))
			}
			out[attr(e, "Id")] = target
		}
		return nil
	})
	return out, err
}

// blocks turns paragraphs, table cells and table rows into lines of text. It
// is shared by the Word and OpenDocument readers. Nested paragraphs and
// tables are merged into the outer one, which keeps the output simple.
type blocks struct {
	out       *sink
	line      strings.Builder
	prefix    string
	paraDepth int
	cellDepth int
	cellParts []string
	row       []string
}

// startPara begins a paragraph; prefix is "#" marks for a heading.
func (b *blocks) startPara(prefix string) {
	if b.paraDepth == 0 {
		b.line.Reset()
		b.prefix = prefix
	}
	b.paraDepth++
}

// setHeading sets the heading marks of the current paragraph.
func (b *blocks) setHeading(level int) {
	if b.paraDepth == 1 && level >= 1 && level <= 6 {
		b.prefix = strings.Repeat("#", level) + " "
	}
}

// text adds text to the current paragraph; text outside a paragraph is ignored.
func (b *blocks) text(s string) {
	if b.paraDepth > 0 {
		b.line.WriteString(s)
	}
}

// endPara finishes a paragraph: a table cell keeps it, anything else writes it.
func (b *blocks) endPara() error {
	if b.paraDepth == 0 {
		return nil
	}
	b.paraDepth--
	if b.paraDepth > 0 {
		return nil
	}
	t := strings.TrimSpace(b.line.String())
	if t == "" {
		return nil
	}
	if b.cellDepth > 0 {
		b.cellParts = append(b.cellParts, t)
		return nil
	}
	return b.out.write(b.prefix + t + "\n")
}

// startCell begins a table cell.
func (b *blocks) startCell() {
	if b.cellDepth == 0 {
		b.cellParts = nil
	}
	b.cellDepth++
}

// endCell finishes a table cell; empty cells are dropped.
func (b *blocks) endCell() {
	if b.cellDepth == 0 {
		return
	}
	b.cellDepth--
	if b.cellDepth == 0 && len(b.cellParts) > 0 {
		b.row = append(b.row, strings.Join(b.cellParts, " "))
	}
}

// endRow writes the cells of a finished table row as one line.
func (b *blocks) endRow() error {
	if b.cellDepth > 0 || len(b.row) == 0 {
		return nil
	}
	line := strings.Join(b.row, " | ")
	b.row = nil
	return b.out.write(line + "\n")
}
