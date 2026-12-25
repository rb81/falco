// This file holds small helpers shared by the API handlers: JSON reading and
// writing with strict limits, error replies and fail-closed redaction.
package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"
)

// withheld replaces text that could not be redacted safely.
const withheld = "[withheld: redaction unavailable]"

// json writes a JSON reply with the given status.
func (s *Server) json(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		http.Error(w, "encoding failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// fail writes a JSON error reply. msg must not contain secrets.
func (s *Server) fail(w http.ResponseWriter, status int, msg string) {
	s.json(w, status, map[string]string{"error": msg})
}

// readJSON decodes one JSON object from the request. It requires the JSON
// content type, rejects unknown fields and trailing data, and relies on the
// body limit set by the session gate.
func (s *Server) readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		s.fail(w, http.StatusUnsupportedMediaType, "JSON required")
		return false
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, "request too large")
		} else {
			s.fail(w, http.StatusBadRequest, "invalid request")
		}
		return false
	}
	if !utf8.Valid(data) {
		s.fail(w, http.StatusBadRequest, "invalid request")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		s.fail(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.fail(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// redact removes known secret values from text. If the redactor is missing or
// refuses the text, the text is withheld rather than shown.
func (s *Server) redact(text string) string {
	if text == "" {
		return ""
	}
	if s.d.Redactor == nil {
		return withheld
	}
	r := s.d.Redactor()
	if r == nil {
		return withheld
	}
	out, err := r.Redact(text)
	if err != nil {
		return withheld
	}
	return out
}

// slug reports whether s is a short lowercase identifier (letters, digits, hyphens).
func slug(s string) bool {
	if s == "" || len(s) > 40 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// cleanText trims text and checks that it is non-empty valid UTF-8 within max bytes.
func cleanText(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	return s, s != "" && len(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
