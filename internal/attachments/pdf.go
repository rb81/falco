// This file turns an uploaded PDF into plain text. The PDF parser is third
// party code reading untrusted bytes, so every call is guarded: panics are
// caught, pages and output are capped, and a time limit stops a hostile file
// from holding the request. The parser runs in memory only and never opens
// links, scripts or embedded files.
package attachments

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ledongthuc/pdf"
)

// PDF extraction limits.
const (
	// maxPages is the most pages read from one PDF.
	maxPages = 500
	// maxTextBytes caps the extracted text of one PDF.
	maxTextBytes = 2 << 20
	// extractTimeout stops a file that takes too long to parse.
	extractTimeout = 30 * time.Second
)

// ErrNoText means the PDF has no readable text layer (for example a scan).
var ErrNoText = errors.New("this PDF has no readable text; attach its pages as images instead")

// ErrBadPDF means the file could not be read as a PDF.
var ErrBadPDF = errors.New("could not read this PDF; it may be damaged or password protected")

// extracted is the outcome of one parse.
type extracted struct {
	text  string
	pages int
	err   error
}

// ExtractPDF returns the text of a PDF and its page count. Pages are
// separated by a "--- page N ---" line so the agent can cite them. Text past
// the size cap is cut. The parse is abandoned after a time limit.
func ExtractPDF(ctx context.Context, data []byte) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, extractTimeout)
	defer cancel()
	done := make(chan extracted, 1)
	go func() { done <- parse(ctx, data) }()
	select {
	case r := <-done:
		return r.text, r.pages, r.err
	case <-ctx.Done():
		return "", 0, fmt.Errorf("%w: took too long", ErrBadPDF)
	}
}

// parse reads the pages one by one. A panic inside the parser becomes
// ErrBadPDF. The context is checked between pages so an abandoned parse stops.
func parse(ctx context.Context, data []byte) (out extracted) {
	defer func() {
		if recover() != nil {
			out = extracted{err: ErrBadPDF}
		}
	}()
	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return extracted{err: ErrBadPDF}
	}
	total := reader.NumPage()
	if total < 1 {
		return extracted{err: ErrBadPDF}
	}
	var b strings.Builder
	for n := 1; n <= total && n <= maxPages && b.Len() < maxTextBytes; n++ {
		if ctx.Err() != nil {
			return extracted{err: ErrBadPDF}
		}
		text := pageText(reader, n)
		if strings.TrimSpace(text) == "" {
			continue
		}
		fmt.Fprintf(&b, "--- page %d ---\n%s\n", n, strings.TrimSpace(text))
	}
	text := b.String()
	if len(text) > maxTextBytes {
		text = strings.ToValidUTF8(text[:maxTextBytes], "")
	}
	if strings.TrimSpace(text) == "" {
		return extracted{err: ErrNoText}
	}
	return extracted{text: strings.ToValidUTF8(text, ""), pages: total}
}

// pageText reads one page, treating a page that fails to parse as empty so
// one bad page does not lose the whole document.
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
