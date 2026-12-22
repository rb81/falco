// This file holds the shared helpers for the Office Open XML writers (DOCX
// and PPTX): building a ZIP package in memory, checking a generated package
// contains a required part, and escaping text for XML. XLSX is written with
// Excelize instead; these helpers serve the fixed-profile stdlib writers.
package documents

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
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

// checkZipPackage verifies a generated Office package beyond the required
// part: every XML part must be well-formed, and every part must have a content
// type (a Default extension or an Override), so strict consumers accept the
// file. It runs on DOCX, XLSX and PPTX output before the bytes are returned.
func checkZipPackage(data []byte) error {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	defaults := map[string]bool{}
	overrides := map[string]bool{}
	for _, f := range r.File {
		if f.Name != "[Content_Types].xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return err
		}
		var ct struct {
			Defaults []struct {
				Extension string `xml:"Extension,attr"`
			} `xml:"Default"`
			Overrides []struct {
				PartName string `xml:"PartName,attr"`
			} `xml:"Override"`
		}
		if err := xml.Unmarshal(content, &ct); err != nil {
			return errors.New("the content-types part is not well-formed XML")
		}
		for _, d := range ct.Defaults {
			defaults[strings.ToLower(d.Extension)] = true
		}
		for _, o := range ct.Overrides {
			overrides[o.PartName] = true
		}
	}
	if len(defaults) == 0 && len(overrides) == 0 {
		return errors.New("the package declares no content types")
	}
	for _, f := range r.File {
		name := f.Name
		if name == "[Content_Types].xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		if strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".rels") {
			dec := xml.NewDecoder(rc)
			for {
				_, err := dec.Token()
				if err == io.EOF {
					break
				}
				if err != nil {
					rc.Close()
					return fmt.Errorf("part %s is not well-formed XML: %w", name, err)
				}
			}
		}
		rc.Close()
		if overrides["/"+name] {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
		if !defaults[ext] {
			return fmt.Errorf("part %s has no content type", name)
		}
	}
	return nil
}
