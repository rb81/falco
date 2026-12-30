// Package redact replaces explicitly supplied secret values in bounded text.
// See docs/redaction.md.
package redact

import (
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	// MaxSecrets limits the number of supplied values, including duplicates.
	MaxSecrets = 64
	// MaxSecretBytes limits the UTF-8 byte length of each secret.
	MaxSecretBytes = 4096
	// MaxTotalSecretBytes limits the combined byte length, including duplicates.
	MaxTotalSecretBytes = 64 * 1024
	// MaxTextBytes limits the UTF-8 byte length of the input text.
	MaxTextBytes = 256 * 1024
	// MaxOutputBytes bounds worker output input and expanded redacted output.
	MaxOutputBytes = 16 << 20
	// Marker replaces each contiguous range covered by one or more matches.
	Marker = "[REDACTED]"
)

// Redactor holds the validated values to match. It is safe for concurrent use.
type Redactor struct {
	secrets []string
}

// New validates and copies the list of values, ignoring duplicates.
// An empty list is allowed; individual values must be nonempty valid UTF-8.
func New(secrets []string) (*Redactor, error) {
	if len(secrets) > MaxSecrets {
		return nil, errors.New("too many secrets")
	}

	unique := make(map[string]struct{}, len(secrets))
	values := make([]string, 0, len(secrets))
	total := 0
	for _, secret := range secrets {
		if len(secret) == 0 || len(secret) > MaxSecretBytes || !utf8.ValidString(secret) {
			return nil, errors.New("invalid secret")
		}
		total += len(secret)
		if total > MaxTotalSecretBytes {
			return nil, errors.New("secrets exceed total size limit")
		}
		if _, ok := unique[secret]; !ok {
			unique[secret] = struct{}{}
			values = append(values, strings.Clone(secret))
		}
	}
	return &Redactor{secrets: values}, nil
}

// With returns a redactor that matches this redactor's values plus the extra
// ones, for secrets that exist only for one call — an OAuth access token
// refreshed on the way — and therefore are not in the stored snapshot. The
// limits of New apply to the combined list, so a call that cannot redact its
// own token fails instead of leaking it.
func (r *Redactor) With(extra ...string) (*Redactor, error) {
	combined := make([]string, 0, len(r.secrets)+len(extra))
	if r != nil {
		combined = append(combined, r.secrets...)
	}
	combined = append(combined, extra...)
	return New(combined)
}

// Redact replaces all ranges covered by exact matches in the original text.
// It returns no text on invalid input or if the result contains a secret.
func (r *Redactor) Redact(text string) (string, error) {
	return r.redact(text, MaxTextBytes)
}

// RedactOutput matches an entire bounded worker output before storage truncates it.
// It fails without text if either input or expanded output exceeds the ceiling.
func (r *Redactor) RedactOutput(text string) (string, error) {
	return r.redact(text, MaxOutputBytes)
}

// redact shares exact matching and verification across the two input ceilings.
func (r *Redactor) redact(text string, maxInput int) (string, error) {
	if r == nil || len(text) > maxInput || !utf8.ValidString(text) {
		return "", errors.New("invalid text")
	}
	if len(r.secrets) == 0 || len(text) == 0 {
		return text, nil
	}

	// Difference counts merge overlapping matches without work proportional to
	// their lengths, even when many long matches overlap at every byte.
	delta := make([]int32, len(text)+1)
	matched := false
	for _, secret := range r.secrets {
		if markMatches(text, secret, delta) {
			matched = true
		}
	}
	output := text
	if matched {
		var result strings.Builder
		var active int32
		plainStart := 0
		for i := 0; i < len(text); i++ {
			previous := active
			active += delta[i]
			if previous == 0 && active > 0 {
				if result.Len()+i-plainStart+len(Marker) > MaxOutputBytes {
					return "", errors.New("redacted output exceeds size limit")
				}
				result.WriteString(text[plainStart:i])
				result.WriteString(Marker)
			} else if previous > 0 && active == 0 {
				plainStart = i
			}
		}
		if active == 0 {
			if result.Len()+len(text)-plainStart > MaxOutputBytes {
				return "", errors.New("redacted output exceeds size limit")
			}
			result.WriteString(text[plainStart:])
		}
		output = result.String()
	}

	for _, secret := range r.secrets {
		if strings.Contains(output, secret) {
			return "", errors.New("redaction failed")
		}
	}
	return output, nil
}

// markMatches finds overlapping matches in linear time using a prefix table.
func markMatches(text, secret string, delta []int32) bool {
	prefix := make([]int, len(secret))
	for i, length := 1, 0; i < len(secret); i++ {
		for length > 0 && secret[i] != secret[length] {
			length = prefix[length-1]
		}
		if secret[i] == secret[length] {
			length++
		}
		prefix[i] = length
	}

	matched := false
	for i, length := 0, 0; i < len(text); i++ {
		for length > 0 && text[i] != secret[length] {
			length = prefix[length-1]
		}
		if text[i] == secret[length] {
			length++
		}
		if length == len(secret) {
			delta[i+1-length]++
			delta[i+1]--
			matched = true
			length = prefix[length-1]
		}
	}
	return matched
}
