// Package docconv turns a document into plain text. It reads PDF, plain text,
// Word (docx), Excel (xlsx), PowerPoint (pptx) and OpenDocument (odt, ods,
// odp) files. The file type is decided by the bytes, never by a name.
//
// The input is untrusted, so the converter is built to be harmless:
//   - it is pure Go, works in memory and never runs, opens or fetches anything
//     (no macros, no links, no embedded objects, no external converter);
//   - Office and OpenDocument files are ZIP archives of XML. Entry count,
//     expanded size (against zip bombs), XML nesting depth and the number of
//     XML tokens are capped, and XML entities are never expanded;
//   - a time limit, panic recovery and a bound on how many files are parsed at
//     once stop a file that breaks the parser from hanging the caller or
//     piling up work;
//   - legacy binary Office files (.doc, .xls, .ppt), encrypted files and
//     scans without a text layer (no OCR) are refused with a clear reason.
//
// The output is text with structure markers: "--- page N ---", "--- sheet
// NAME ---", "--- slide N ---" and Markdown "#" headings. See docs/library.md.
package docconv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits. They are fixed so a hostile file cannot choose its own budget.
const (
	// MaxInputBytes is the largest file the converter accepts.
	MaxInputBytes = 50 << 20
	// MaxTextBytes caps the text produced from one file.
	MaxTextBytes = 2 << 20
	// Timeout stops a file that takes too long.
	Timeout = 30 * time.Second

	// maxEntries is the most entries a ZIP archive may list.
	maxEntries = 10000
	// maxPartBytes caps one expanded XML part and maxExpandedBytes all parts of
	// one file together, whatever the archive claims about its sizes.
	maxPartBytes     = 64 << 20
	maxExpandedBytes = 256 << 20
	// maxDeclaredBytes refuses an archive whose entries claim more than this in total.
	maxDeclaredBytes = 2 << 30
	// maxDepth is the deepest XML nesting accepted.
	maxDepth = 128
	// maxTokens is the most XML tokens read from one file.
	maxTokens = 40_000_000
	// maxSharedBytes caps the shared strings kept in memory for a spreadsheet.
	maxSharedBytes = 16 << 20
	// maxUnits caps pages, sheets or slides read from one file.
	maxUnits = 500
	// maxConcurrentParses bounds how many files are parsed at the same time. A
	// parser inside a third-party reader cannot be interrupted mid-call, so a
	// hostile file can keep its goroutine busy past the time limit; the bound
	// keeps a burst of such files from accumulating without limit. The residual
	// risk (a few stuck parsers delay later conversions) is in docs/library.md.
	maxConcurrentParses = 4
)

// parseSlots holds one token per file being parsed; see maxConcurrentParses.
var parseSlots = make(chan struct{}, maxConcurrentParses)

// Format names a supported file type.
type Format string

// The supported formats. Markdown and CSV are plain text and are kept as is.
const (
	PDF  Format = "pdf"
	Text Format = "text"
	DOCX Format = "docx"
	XLSX Format = "xlsx"
	PPTX Format = "pptx"
	ODT  Format = "odt"
	ODS  Format = "ods"
	ODP  Format = "odp"
)

// Errors a caller can test with errors.Is. Their text is safe to show.
var (
	// ErrUnsupported means the bytes are not one of the supported types.
	ErrUnsupported = errors.New("unsupported file type; supported: PDF, text, Markdown, CSV, docx, xlsx, pptx, odt, ods, odp")
	// ErrLegacy means a binary Office file (or an encrypted Office file).
	ErrLegacy = errors.New("legacy binary Office files (.doc, .xls, .ppt) and password-protected Office files are not supported; save as docx, xlsx, pptx or PDF")
	// ErrEncrypted means the file is password protected.
	ErrEncrypted = errors.New("this file is password protected")
	// ErrNoText means the file has no readable text (for example a scanned PDF; there is no OCR).
	ErrNoText = errors.New("this file has no readable text (scanned pages are not read; there is no OCR)")
	// ErrBad means the file is damaged or could not be read.
	ErrBad = errors.New("could not read this file; it may be damaged")
	// ErrTooComplex means a safety limit was hit (size, nesting, entries, time).
	ErrTooComplex = errors.New("this file is too large or too complex to read safely")
)

// Result is a converted file.
type Result struct {
	Format Format
	Text   string
	// Units counts pages (PDF), sheets (xlsx, ods) or slides (pptx, odp); 0 otherwise.
	Units int
	// Truncated is true when text was cut at MaxTextBytes or a unit cap.
	Truncated bool
}

// Detect decides the format from the bytes alone.
func Detect(data []byte) (Format, error) {
	head := data[:min(len(data), 1024)]
	switch {
	case bytes.Contains(head, []byte("%PDF-")):
		return PDF, nil
	case bytes.HasPrefix(data, []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}):
		return "", ErrLegacy
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		return detectZip(data)
	}
	if looksLikeText(data) {
		return Text, nil
	}
	return "", ErrUnsupported
}

// outcome carries a conversion across the goroutine boundary.
type outcome struct {
	res Result
	err error
}

// Convert returns the text of a file. It gives up after Timeout, and a panic
// inside a parser becomes ErrBad, so one hostile file cannot hang or crash
// the caller. At most maxConcurrentParses files are parsed at once: a parser
// stuck inside a third-party call cannot be stopped and keeps its slot until
// it returns, so a converter busy with such files refuses more work at the
// time limit instead of piling up goroutines.
func Convert(ctx context.Context, data []byte) (Result, error) {
	if len(data) == 0 {
		return Result{}, ErrBad
	}
	if len(data) > MaxInputBytes {
		return Result{}, ErrTooComplex
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Result{}, ErrTooComplex
	}
	// Wait for a free parser slot, giving up at the time limit.
	select {
	case parseSlots <- struct{}{}:
	case <-ctx.Done():
		return Result{}, ErrTooComplex
	}
	done := make(chan outcome, 1)
	go func() {
		// The slot is held until parsing ends, not until Convert returns: a
		// parser that outlives the time limit still counts as busy.
		defer func() { <-parseSlots }()
		defer func() {
			if recover() != nil {
				done <- outcome{err: ErrBad}
			}
		}()
		res, err := convert(ctx, data)
		done <- outcome{res, err}
	}()
	select {
	case o := <-done:
		return o.res, o.err
	case <-ctx.Done():
		return Result{}, ErrTooComplex
	}
}

// convert picks the reader for the detected format and checks the result.
func convert(ctx context.Context, data []byte) (Result, error) {
	format, err := Detect(data)
	if err != nil {
		return Result{}, err
	}
	var res Result
	switch format {
	case PDF:
		res, err = convertPDF(ctx, data)
	case Text:
		res, err = convertText(data)
	default:
		res, err = convertZip(ctx, format, data)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Result{}, ErrTooComplex
	}
	if err != nil {
		return Result{}, err
	}
	res.Format = format
	res.Text = strings.ToValidUTF8(strings.ReplaceAll(res.Text, "\x00", ""), "")
	if strings.TrimSpace(res.Text) == "" {
		return Result{}, ErrNoText
	}
	return res, nil
}

// errFull is the internal signal that the text cap is reached; it is not an
// error to the caller, the text is simply cut.
var errFull = errors.New("text limit reached")

// sink collects output text up to a limit.
type sink struct {
	b         strings.Builder
	limit     int
	truncated bool
}

// write appends text. When the limit is reached it keeps what fits (without
// splitting a character), marks the sink truncated and returns errFull.
func (s *sink) write(text string) error {
	room := s.limit - s.b.Len()
	if len(text) <= room {
		s.b.WriteString(text)
		return nil
	}
	end := max(room, 0)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	s.b.WriteString(text[:end])
	s.truncated = true
	return errFull
}

// wrapBad turns a low-level read error into ErrBad, keeping limit errors.
func wrapBad(err error) error {
	switch {
	case err == nil, errors.Is(err, errFull), errors.Is(err, ErrTooComplex), errors.Is(err, ErrEncrypted),
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return fmt.Errorf("%w: %s", ErrBad, "invalid structure")
}
