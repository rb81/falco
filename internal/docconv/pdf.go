// This file reads the text layer of a PDF. The parser is third-party code
// reading untrusted bytes, so a panic is caught, pages are capped and the
// context is checked between pages. The parser runs in memory only and never
// opens links, scripts or embedded files. Scanned pages are not read (no OCR).
package docconv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ledongthuc/pdf"
)

// convertPDF reads pages one by one, writing "--- page N ---" before each
// page that has text. A page that fails to parse counts as empty, so one bad
// page does not lose the document. A password-protected file is ErrEncrypted.
func convertPDF(ctx context.Context, data []byte) (Result, error) {
	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if errors.Is(err, pdf.ErrInvalidPassword) {
		return Result{}, ErrEncrypted
	}
	if err != nil {
		return Result{}, ErrBad
	}
	total := reader.NumPage()
	if total < 1 {
		return Result{}, ErrBad
	}
	out := &sink{limit: MaxTextBytes}
	pages := total
	if pages > maxUnits {
		pages = maxUnits
		out.truncated = true
	}
	for n := 1; n <= pages; n++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		text := strings.TrimSpace(pageText(reader, n))
		if text == "" {
			continue
		}
		if err := out.write(fmt.Sprintf("--- page %d ---\n%s\n", n, text)); err != nil {
			break
		}
	}
	return Result{Text: out.b.String(), Units: total, Truncated: out.truncated}, nil
}

// pageText reads one page and treats a failure as an empty page.
func pageText(r *pdf.Reader, n int) (text string) {
	defer func() {
		if recover() != nil {
			text = ""
		}
	}()
	t, err := r.Page(n).GetPlainText(nil)
	if err != nil {
		return ""
	}
	return t
}
