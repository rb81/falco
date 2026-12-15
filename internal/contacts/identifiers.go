// This file checks and normalises the addresses (identifiers) a channel uses.
// Identifier types are generic shapes, not providers: the plugin declares which
// ones it understands and the adapter validates every address before it is
// stored or sent anywhere.
package contacts

import (
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	phoneRE  = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	handleRE = regexp.MustCompile(`^@?[a-z0-9_.-]{1,64}$`)
	idRE     = regexp.MustCompile(`^[A-Za-z0-9_:.\-]{1,128}$`)
)

// NormalizeIdentifier validates an address of the given type and returns its
// canonical form (for example a lower-case email), so the same person is one
// contact however the address was typed.
func NormalizeIdentifier(typ, raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n\t") {
		return "", fmt.Errorf("identifier is empty or contains control characters")
	}
	switch typ {
	case "email":
		if len(v) > 254 || strings.ContainsAny(v, " <>,;\"()") {
			return "", fmt.Errorf("not a plain email address")
		}
		a, err := mail.ParseAddress(v)
		if err != nil || !strings.EqualFold(a.Address, v) {
			return "", fmt.Errorf("not a valid email address")
		}
		at := strings.LastIndex(v, "@")
		if !strings.Contains(v[at+1:], ".") {
			return "", fmt.Errorf("email domain must contain a dot")
		}
		return strings.ToLower(v), nil
	case "phone":
		p := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(v)
		if !phoneRE.MatchString(p) {
			return "", fmt.Errorf("phone numbers must be international, like +441234567890")
		}
		return p, nil
	case "handle":
		h := strings.ToLower(v)
		if !handleRE.MatchString(h) {
			return "", fmt.Errorf("not a valid handle")
		}
		return h, nil
	case "id":
		if !idRE.MatchString(v) {
			return "", fmt.Errorf("not a valid id")
		}
		return v, nil
	}
	return "", fmt.Errorf("unknown identifier type %q", typ)
}
