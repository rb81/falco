// This file holds the custom-header support of plugin instances: the entry
// shape a user-pasted server configuration stores, its validation, and the
// store method that keeps the referenced secrets. A plugin declares a
// header binding in its metadata (see pluginmeta.HeaderBinding); the entries
// below are instance data, validated here and resolved into runtime secret
// bindings by RuntimeConfig, so a secret is injected only into the header and
// destination the configuration names.
package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"falco/internal/pluginmeta"
	"falco/internal/secrets"
)

// maxHeaderEntries bounds the custom headers one instance may carry, and
// maxHeadersBytes bounds their stored JSON.
const (
	maxHeaderEntries = 32
	maxHeadersBytes  = 8192
)

// secretNamePattern matches the names instance-scoped secrets may take when
// they are not declared settings: a lowercase identifier, so a name can never
// collide with a setting or smuggle characters into a header reference.
var secretNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ValidSecretName reports whether name may name an instance-scoped secret.
func ValidSecretName(name string) bool {
	return secretNamePattern.MatchString(name)
}

// HeaderEntry is one custom header of an instance's user-pasted configuration:
// either a plain value, or a secret reference whose value the runtime injects
// into the bound header as prefix + secret + suffix. The secret name refers to
// a secret stored in the instance's scope, never to a value carried here.
// Label is the human name of the input the secret came from, shown on the
// settings page; it is metadata, never a value.
type HeaderEntry struct {
	Header string `json:"header"`
	Value  string `json:"value,omitempty"`
	Secret string `json:"secret,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	Suffix string `json:"suffix,omitempty"`
	Label  string `json:"label,omitempty"`
}

// ParseHeaderEntries decodes and validates the JSON list of custom headers an
// instance stores under a header-binding setting. Every entry must name a
// legal header and carry either a plain value or a valid secret reference;
// header names are deduplicated case-insensitively, and no value may contain
// characters that could inject a second header.
func ParseHeaderEntries(raw string) ([]HeaderEntry, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > maxHeadersBytes {
		return nil, fmt.Errorf("%w: custom headers are too large", ErrInvalid)
	}
	var entries []HeaderEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, fmt.Errorf("%w: custom headers are not valid JSON", ErrInvalid)
	}
	if len(entries) > maxHeaderEntries {
		return nil, fmt.Errorf("%w: too many custom headers", ErrInvalid)
	}
	seen := map[string]bool{}
	for i, e := range entries {
		if !pluginmeta.ValidHeaderName(e.Header) {
			return nil, fmt.Errorf("%w: custom header %d has an invalid name", ErrInvalid, i+1)
		}
		key := strings.ToLower(e.Header)
		if seen[key] {
			return nil, fmt.Errorf("%w: duplicate custom header %q", ErrInvalid, e.Header)
		}
		seen[key] = true
		if strings.ContainsAny(e.Value+e.Prefix+e.Suffix+e.Label, "\r\n\x00") {
			return nil, fmt.Errorf("%w: custom header %q has invalid characters", ErrInvalid, e.Header)
		}
		if len([]rune(e.Label)) > 200 {
			return nil, fmt.Errorf("%w: custom header %q has too long a label", ErrInvalid, e.Header)
		}
		if e.Secret != "" {
			if e.Value != "" || !ValidSecretName(e.Secret) {
				return nil, fmt.Errorf("%w: custom header %q has an invalid secret reference", ErrInvalid, e.Header)
			}
		} else if e.Value == "" {
			return nil, fmt.Errorf("%w: custom header %q has neither a value nor a secret", ErrInvalid, e.Header)
		}
	}
	return entries, nil
}

// SetInstanceSecrets stores new values for the named secrets of one instance
// and clears the named ones. The names are not declared settings: the caller
// (an adapter's web layer) names them after the inputs of a user-pasted
// configuration, and this method checks them again. Empty updates are ignored.
// The redactor snapshot is rebuilt in the same transaction, so a stored value
// is never unredactable.
func (s *Store) SetInstanceSecrets(ctx context.Context, instanceID string, updates map[string]string, cleared []string) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.getInstanceLocked(ctx, instanceID); err != nil {
		return err
	}
	values := map[string]string{}
	for name, val := range updates {
		if !ValidSecretName(name) {
			return fmt.Errorf("%w: invalid secret name %q", ErrInvalid, name)
		}
		if val != "" {
			values[name] = val
		}
	}
	clearMap := make(map[string]bool, len(cleared))
	for _, name := range cleared {
		if !ValidSecretName(name) {
			return fmt.Errorf("%w: invalid secret name %q", ErrInvalid, name)
		}
		clearMap[name] = true
	}
	if err := s.validateCandidateSecrets(ctx, instanceID, values, clearMap); err != nil {
		return err
	}
	return s.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
		if sec == nil {
			return fmt.Errorf("%w: secrets store is required", ErrInvalid)
		}
		for name := range clearMap {
			if err := sec.Delete(ctx, secretScope(instanceID), name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return fmt.Errorf("delete plugin secret: %w", err)
			}
		}
		for name, val := range values {
			if err := sec.Set(ctx, secretScope(instanceID), name, []byte(val)); err != nil {
				return fmt.Errorf("store plugin secret: %w", err)
			}
		}
		return nil
	})
}
