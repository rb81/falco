// This file validates bounded file-tool arguments before any future backend call.
package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	opaqueIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{22,128}$`)
	cursorPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)
	etagPattern     = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
	versionPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
)

// ValidateArguments rejects unknown fields, oversized requests and values that
// could be confused with filesystem paths or unrestricted transfer requests.
func ValidateArguments(operation string, raw []byte) error {
	if len(raw) == 0 || len(raw) > MaxArgsBytes {
		return invalidArguments("request is empty or too large")
	}
	switch operation {
	case OpListFiles:
		var in struct {
			FolderID string `json:"folder_id"`
			Limit    *int   `json:"limit"`
			After    string `json:"after"`
		}
		if err := decodeStrict(raw, &in); err != nil {
			return invalidArguments("request shape is invalid")
		}
		if err := optionalID(in.FolderID); err != nil {
			return err
		}
		if err := validatePage(in.Limit, in.After); err != nil {
			return err
		}
	case OpReadFile:
		var in struct {
			FileID  string `json:"file_id"`
			Offset  *int64 `json:"offset"`
			Length  *int   `json:"length"`
			Version string `json:"version"`
		}
		if err := decodeStrict(raw, &in); err != nil || !validOpaqueID(in.FileID) {
			return invalidArguments("file_id is required and must be an opaque ID")
		}
		offset := int64(0)
		if in.Offset != nil {
			offset = *in.Offset
		}
		if offset < 0 || offset > MaxAgentReadOffset {
			return invalidArguments("offset is outside the supported file range")
		}
		if in.Length != nil && (*in.Length < 1 || *in.Length > MaxReadPageBytes) {
			return invalidArguments("length must be between 1 and %d bytes", MaxReadPageBytes)
		}
		length := MaxReadPageBytes
		if in.Length != nil {
			length = *in.Length
		}
		if offset+int64(length) > MaxAgentReadOffset {
			return invalidArguments("requested page is outside the supported file range")
		}
		if offset > 0 && !validVersion(in.Version) {
			return invalidArguments("a continuation requires a version token")
		}
		if in.Version != "" && !validVersion(in.Version) {
			return invalidArguments("version token is invalid")
		}
	case OpSearchFiles:
		var in struct {
			Query    string `json:"query"`
			FolderID string `json:"folder_id"`
			Limit    *int   `json:"limit"`
			After    string `json:"after"`
		}
		if err := decodeStrict(raw, &in); err != nil {
			return invalidArguments("request shape is invalid")
		}
		if strings.TrimSpace(in.Query) == "" || len(in.Query) > MaxSearchQuerySize ||
			!utf8.ValidString(in.Query) || hasControl(in.Query) {
			return invalidArguments("query must be short, non-empty text")
		}
		if err := optionalID(in.FolderID); err != nil {
			return err
		}
		if err := validatePage(in.Limit, in.After); err != nil {
			return err
		}
	case OpWriteFile:
		var in struct {
			ParentID string  `json:"parent_id"`
			Name     *string `json:"name"`
			Text     *string `json:"text"`
		}
		if err := decodeStrict(raw, &in); err != nil || in.Name == nil || in.Text == nil {
			return invalidArguments("name and text are required")
		}
		if err := optionalID(in.ParentID); err != nil {
			return err
		}
		if err := validateName(*in.Name); err != nil {
			return err
		}
		if err := validateText(*in.Text); err != nil {
			return err
		}
	case OpReplaceFile:
		var in struct {
			FileID       string  `json:"file_id"`
			Text         *string `json:"text"`
			ExpectedETag string  `json:"expected_etag"`
		}
		if err := decodeStrict(raw, &in); err != nil || !validOpaqueID(in.FileID) || in.Text == nil {
			return invalidArguments("file_id and text are required")
		}
		if err := validateText(*in.Text); err != nil {
			return err
		}
		if !validVersion(in.ExpectedETag) {
			return invalidArguments("a valid version token from a prior read is required")
		}
	case OpMoveFile:
		var in struct {
			FileID              string `json:"file_id"`
			DestinationFolderID string `json:"destination_folder_id"`
			NewName             string `json:"new_name"`
			ExpectedETag        string `json:"expected_etag"`
		}
		if err := decodeStrict(raw, &in); err != nil ||
			!validOpaqueID(in.FileID) || !validOpaqueID(in.DestinationFolderID) {
			return invalidArguments("file and destination folder IDs are required")
		}
		if in.NewName != "" {
			if err := validateName(in.NewName); err != nil {
				return err
			}
		}
		if !validVersion(in.ExpectedETag) {
			return invalidArguments("a valid version token from a prior read is required")
		}
	case OpDeleteFile:
		var in struct {
			FileID       string `json:"file_id"`
			ExpectedETag string `json:"expected_etag"`
		}
		if err := decodeStrict(raw, &in); err != nil || !validOpaqueID(in.FileID) {
			return invalidArguments("file_id is required and must be an opaque ID")
		}
		if !validVersion(in.ExpectedETag) {
			return invalidArguments("a valid version token from a prior read is required")
		}
	default:
		return ErrToolDenied
	}
	return nil
}

// decodeStrict rejects duplicate keys, unknown fields, malformed JSON and trailing values.
func decodeStrict(raw []byte, target any) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return fmt.Errorf("request must be an object")
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("invalid UTF-8")
	}
	if !validJSONUnicodeEscapes(raw) {
		return fmt.Errorf("invalid Unicode escape")
	}
	duplicates := json.NewDecoder(bytes.NewReader(raw))
	if err := scanJSONValue(duplicates); err != nil {
		return err
	}
	if _, err := duplicates.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing JSON")
	}
	return nil
}

// validJSONUnicodeEscapes rejects unpaired UTF-16 surrogate escapes.
func validJSONUnicodeEscapes(raw []byte) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			inString = !inString
		case '\\':
			if !inString {
				continue
			}
			if i+1 >= len(raw) {
				return false
			}
			if raw[i+1] != 'u' {
				i++
				continue
			}
			if i+6 > len(raw) {
				return false
			}
			code, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
			if err != nil {
				return false
			}
			switch {
			case code >= 0xD800 && code <= 0xDBFF:
				if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
					return false
				}
				pair, err := strconv.ParseUint(string(raw[i+8:i+12]), 16, 16)
				if err != nil || pair < 0xDC00 || pair > 0xDFFF {
					return false
				}
				i += 11
			case code >= 0xDC00 && code <= 0xDFFF:
				return false
			default:
				i += 5
			}
		}
	}
	return true
}

// scanJSONValue walks one JSON value and rejects repeated object keys.
func scanJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, isDelimiter := token.(json.Delim)
	if !isDelimiter {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if _, duplicate := seen[name]; duplicate {
				return fmt.Errorf("duplicate object key")
			}
			seen[name] = struct{}{}
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return fmt.Errorf("invalid JSON delimiter")
	}
}

// validatePage checks optional page limits and opaque continuation cursors.
func validatePage(limit *int, after string) error {
	if limit != nil && (*limit < 1 || *limit > MaxListLimit) {
		return invalidArguments("limit must be between 1 and %d", MaxListLimit)
	}
	if after != "" && !cursorPattern.MatchString(after) {
		return invalidArguments("continuation cursor is invalid")
	}
	return nil
}

// validOpaqueID reports whether value has the non-path shape used for file IDs.
func validOpaqueID(value string) bool {
	return opaqueIDPattern.MatchString(value)
}

// optionalID checks an optional folder reference without interpreting it as a path.
func optionalID(value string) error {
	if value != "" && !validOpaqueID(value) {
		return invalidArguments("folder ID is invalid")
	}
	return nil
}

// validateName accepts one plain filename segment and rejects path syntax and
// control or invisible format characters that could render deceptively.
func validateName(name string) error {
	if name == "" || len(name) > MaxNameBytes || !utf8.ValidString(name) ||
		name == "." || name == ".." || strings.ContainsAny(name, `/\:`) ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || hasControl(name) {
		return invalidArguments("name must be one safe filename segment")
	}
	return nil
}

// validateText accepts bounded UTF-8 content without interpreting its contents.
func validateText(text string) error {
	if len(text) > MaxWriteBytes || !utf8.ValidString(text) {
		return invalidArguments("text must be valid UTF-8 and at most %d bytes", MaxWriteBytes)
	}
	return nil
}

// validateETag checks an optional printable version token.
func validateETag(value string) error {
	if value != "" && !etagPattern.MatchString(value) {
		return invalidArguments("version token is invalid")
	}
	return nil
}

// validVersion reports whether a non-empty bounded plugin version token is safe to pass back.
func validVersion(value string) bool {
	return versionPattern.MatchString(value)
}

// hasControl reports whether a string contains a control character or an
// invisible Unicode format character (for example a bidi override or a
// zero-width mark) that could render a displayed name deceptively.
func hasControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// invalidArguments constructs a bounded argument error without echoing values.
func invalidArguments(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidArguments, fmt.Sprintf(format, args...))
}
