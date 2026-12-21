// This file inspects WebDAV settings as a canonical, secret-free target proposal.
package filesdav

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"falco/internal/files"
)

// TargetPolicy reads the collection URL but never reads credentials or contacts the server.
type TargetPolicy struct{}

// InspectTarget canonicalizes the configured HTTPS collection into an exact endpoint and path.
func (TargetPolicy) InspectTarget(settings map[string]any) (files.TargetSpec, error) {
	raw, ok := settings["root_url"].(string)
	if !ok {
		return files.TargetSpec{}, ErrInvalidConfig
	}
	endpoint, root, err := canonicalTargetURL(raw)
	if err != nil {
		return files.TargetSpec{}, err
	}
	return files.TargetSpec{Endpoint: endpoint, Root: root}, nil
}

// RequiresServerRootConfirmation reports that WebDAV uses an application path boundary only.
func (TargetPolicy) RequiresServerRootConfirmation() bool { return false }

// RequiresPeerIdentityConfirmation reports that WebDAV does not have a separately pinned peer key.
func (TargetPolicy) RequiresPeerIdentityConfirmation() bool { return false }

// canonicalTargetURL rejects aliases and returns a canonical origin plus normalized collection path.
func canonicalTargetURL(raw string) (string, string, error) {
	raw, err := tidyAddress(raw)
	if err != nil {
		return "", "", err
	}
	if len(raw) == 0 || len(raw) > maxRootURLBytes || strings.ContainsAny(raw, "#%") {
		return "", "", ErrInvalidConfig
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" ||
		u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", ErrInvalidConfig
	}
	host, err := canonicalTargetHost(u.Hostname())
	if err != nil || strings.HasSuffix(u.Host, ":") {
		return "", "", ErrInvalidConfig
	}
	port := uint64(443)
	if rawPort := u.Port(); rawPort != "" {
		port, err = strconv.ParseUint(rawPort, 10, 16)
		if err != nil || port == 0 {
			return "", "", ErrInvalidConfig
		}
	}
	root := u.Path
	if root == "" {
		root = "/"
	}
	if !validCollectionPath(root) {
		return "", "", ErrInvalidConfig
	}
	if len(root) > 1 {
		root = strings.TrimSuffix(root, "/")
	}
	endpoint := "https://" + net.JoinHostPort(host, strconv.FormatUint(port, 10))
	return endpoint, root, nil
}

// canonicalTargetHost permits canonical ASCII DNS names and IP literals for explicit network review.
func canonicalTargetHost(raw string) (string, error) {
	host := strings.ToLower(raw)
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", ErrInvalidConfig
		}
		return ip.String(), nil
	}
	if len(host) == 0 || len(host) > 253 || strings.HasSuffix(host, ".") {
		return "", ErrInvalidConfig
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", ErrInvalidConfig
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrInvalidConfig
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') &&
				(character < '0' || character > '9') && character != '-' {
				return "", ErrInvalidConfig
			}
		}
	}
	return host, nil
}

// validCollectionPath accepts only normalized, unescaped URL path segments. Besides
// letters, digits and "-._~" it allows "@", "+", ",", "=" and ":", which real
// servers use in user folders (for example /remote.php/dav/files/name@example.com).
// Spaces and percent escapes stay refused so one folder has one spelling.
func validCollectionPath(value string) bool {
	if value == "" || value[0] != '/' || strings.Contains(value, "//") ||
		strings.ContainsAny(value, `\?#%`) {
		return false
	}
	trimmed := strings.Trim(value, "/")
	if trimmed != "" {
		for _, component := range strings.Split(trimmed, "/") {
			if component == "." || component == ".." {
				return false
			}
			for _, character := range component {
				if (character < 'a' || character > 'z') &&
					(character < 'A' || character > 'Z') &&
					(character < '0' || character > '9') &&
					!strings.ContainsRune("-._~@+,=:", character) {
					return false
				}
			}
		}
	}
	return true
}

// tidyAddress makes a typed server address forgiving: it trims spaces, adds the missing "https://" and
// refuses plain "http://" with a reason the owner can act on. Everything else is checked as before.
func tidyAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", &files.SettingError{Msg: "Enter the server address, for example webdav.example.com."}
	}
	if scheme, rest, found := strings.Cut(raw, "://"); found {
		if !strings.EqualFold(scheme, "https") {
			return "", &files.SettingError{Msg: "Use a secure address. WebDAV must use https, not " + strings.ToLower(scheme) + "."}
		}
		raw = "https://" + rest
	} else {
		raw = "https://" + raw
	}
	return raw, nil
}
