// This file normalizes the addresses a reading grant or request refers to.
// One canonical form is used everywhere — grant checks, storage, display and
// the actual fetch — so an approved address always means exactly the same
// resource. The egress layer re-vets the address before any network access;
// this file only decides what counts as "the same address".
package reading

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxURLBytes bounds one address, matching the egress layer's limit.
const MaxURLBytes = 8 << 10

// canonicalURL is the normalized form of one address.
type canonicalURL struct {
	Scheme string
	Host   string
	Port   uint16
	// Path is the escaped path; empty means the root "/".
	Path string
	// Query is the raw query string; empty means none.
	Query string
}

// String renders the address for storage and display: the default port is
// omitted, an empty path shows as "/".
func (u canonicalURL) String() string {
	var b strings.Builder
	b.WriteString(u.Scheme)
	b.WriteString("://")
	b.WriteString(u.Host)
	if !u.defaultPort() {
		b.WriteString(":")
		b.WriteString(strconv.Itoa(int(u.Port)))
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	b.WriteString(path)
	if u.Query != "" {
		b.WriteString("?")
		b.WriteString(u.Query)
	}
	return b.String()
}

// defaultPort reports whether the port is the scheme's default.
func (u canonicalURL) defaultPort() bool {
	return (u.Scheme == "https" && u.Port == 443) || (u.Scheme == "http" && u.Port == 80)
}

// hostKey is the part a host grant covers: scheme, host and port.
func (u canonicalURL) hostKey() string {
	return u.Scheme + "://" + u.Host + ":" + strconv.Itoa(int(u.Port))
}

// NormalizeURL validates one address and returns its canonical form. Only
// http and https are accepted (plain http only when the instance allows it),
// never userinfo or fragments, and internationalized names must be ASCII
// A-labels, as the egress layer requires.
func NormalizeURL(raw string, allowHTTP bool) (canonicalURL, error) {
	var out canonicalURL
	if raw == "" || len(raw) > MaxURLBytes {
		return out, fmt.Errorf("address must be 1 to %d bytes", MaxURLBytes)
	}
	if !utf8.ValidString(raw) {
		return out, fmt.Errorf("address is not valid UTF-8")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return out, fmt.Errorf("address does not parse: %v", err)
	}
	if u.Opaque != "" {
		return out, fmt.Errorf("address must name a host")
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return out, fmt.Errorf("plain http is not allowed for this account")
		}
	default:
		return out, fmt.Errorf("only http and https addresses can be read")
	}
	if u.User != nil {
		return out, fmt.Errorf("addresses with a user name or password are not allowed")
	}
	if u.Fragment != "" {
		return out, fmt.Errorf("addresses with a fragment (#...) are not allowed")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return out, fmt.Errorf("address must name a host")
	}
	if len(host) > 255 {
		return out, fmt.Errorf("host name is too long")
	}
	for _, r := range host {
		if r > 127 {
			return out, fmt.Errorf("internationalized host names must be ASCII (punycode)")
		}
		if r <= 0x20 || r == 0x7f {
			return out, fmt.Errorf("host name contains a control character or space")
		}
	}
	if strings.HasSuffix(host, ".") {
		return out, fmt.Errorf("host name must not end with a dot")
	}
	port := uint16(443)
	if scheme == "http" {
		port = 80
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return out, fmt.Errorf("port %q is not valid", p)
		}
		port = uint16(n)
	}
	path := u.EscapedPath()
	if len(path) > 4096 {
		return out, fmt.Errorf("path is too long")
	}
	query := u.RawQuery
	if len(query) > 4096 {
		return out, fmt.Errorf("query is too long")
	}
	out = canonicalURL{Scheme: scheme, Host: host, Port: port, Path: path, Query: query}
	return out, nil
}
