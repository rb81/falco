// This file enumerates stored secret identifiers and collects values for redaction snapshots.
package secrets

import (
	"context"
	"fmt"
)

// Ref identifies a stored secret without exposing its value.
type Ref struct {
	Scope string
	Name  string
}

// ListRefs returns stored secret identifiers in scope/name order without decrypting values.
func (s *Store) ListRefs(ctx context.Context, scope string) ([]Ref, error) {
	if s == nil || s.db == nil || s.aead == nil {
		return nil, fmt.Errorf("%w: uninitialized secrets store", ErrInvalid)
	}
	var query string
	var args []any
	if scope != "" {
		if !validName(scope) {
			return nil, ErrInvalid
		}
		query = `SELECT scope, name FROM secrets_values WHERE scope = ? ORDER BY scope, name`
		args = []any{scope}
	} else {
		query = `SELECT scope, name FROM secrets_values ORDER BY scope, name`
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list secret references: %w", err)
	}
	defer rows.Close()
	var refs []Ref
	for rows.Next() {
		var r Ref
		if err := rows.Scan(&r.Scope, &r.Name); err != nil {
			return nil, fmt.Errorf("scan secret reference: %w", err)
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate secret references: %w", err)
	}
	return refs, nil
}

// AllValues decrypts all stored secret values for trusted core redaction snapshot assembly.
// Callers must fail closed if any decryption fails or values exceed redactor bounds.
func (s *Store) AllValues(ctx context.Context) ([][]byte, error) {
	if s == nil || s.db == nil || s.aead == nil {
		return nil, fmt.Errorf("%w: uninitialized secrets store", ErrInvalid)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT scope, name,
		CASE WHEN typeof(value) = 'blob' AND length(value) <= ? THEN value END
		FROM secrets_values ORDER BY scope, name`,
		maxValueBytes+s.aead.NonceSize()+s.aead.Overhead())
	if err != nil {
		return nil, fmt.Errorf("read secrets for snapshot: %w", err)
	}
	defer rows.Close()
	var values [][]byte
	for rows.Next() {
		var scope, name string
		var encrypted []byte
		if err := rows.Scan(&scope, &name, &encrypted); err != nil {
			return nil, fmt.Errorf("scan secret snapshot: %w", err)
		}
		if !validName(scope) || !validName(name) || encrypted == nil {
			return nil, ErrInvalid
		}
		plain, err := unseal(s.aead, encrypted, identity(scope, name))
		if err != nil {
			return nil, err
		}
		values = append(values, plain)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate secrets snapshot: %w", err)
	}
	return values, nil
}
