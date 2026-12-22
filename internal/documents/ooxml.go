// This file holds the shared helpers for the Office Open XML writers (DOCX
// and PPTX): building a ZIP package in memory, checking a generated package
// contains a required part, and escaping text for XML. XLSX is written with
// Excelize instead; these helpers serve the fixed-profile stdlib writers.
package documents

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
)

// zipPackage writes the named parts into an in-memory ZIP archive, first part
// first, and returns the bytes. Part names are fixed by the writers, never
// taken from input.
func zipPackage(parts [][2]string) ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, part := range parts {
		entry, err := w.Create(part[0])
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(entry, part[1]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// zipHasPart reports whether data is a ZIP archive containing the named part.
// It is the output sniff test for the Office formats: the bytes must match
// the claimed format, never a name or a declared type.
func zipHasPart(data []byte, part string) bool {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return false
	}
	for _, file := range reader.File {
		if file.Name == part {
			return true
		}
	}
	return false
}

// xmlEscape escapes text for inclusion in an XML element.
func xmlEscape(s string) string {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return ""
	}
	return buf.String()
}
