// This file parses bounded WebDAV multistatus replies without trusting remote XML.
package filesdav

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"

	"falco/internal/httpegress"
)

const (
	davNamespace  = "DAV:"
	maxXMLDepth   = 16
	maxXMLNodes   = 120_000
	maxXMLEntries = MaxListEntries + 1
)

// xmlNode is a small, size-bounded tree used to validate only known DAV fields.
type xmlNode struct {
	name     xml.Name
	text     strings.Builder
	children []*xmlNode
}

// parseListing parses one 207 response and keeps only direct children of the
// requested collection.
func parseListing(data []byte, requestURL string, root *url.URL, rootPath string) ([]Entry, error) {
	tree, err := parseXMLTree(data)
	if err != nil || tree.name.Space != davNamespace || tree.name.Local != "multistatus" {
		return nil, ErrMalformedResponse
	}
	folder, err := resolveHref(requestURL, requestURL, root, rootPath)
	if err != nil {
		return nil, err
	}
	responses := namedChildren(tree, davNamespace, "response")
	if len(responses) == 0 {
		return nil, ErrMalformedResponse
	}
	if len(responses) > maxXMLEntries {
		return nil, ErrListingTooLarge
	}
	entries := make([]Entry, 0, len(responses))
	seen := make(map[string]struct{}, len(responses))
	for _, response := range responses {
		entry, isRoot, err := parseResponse(response, requestURL, root, rootPath)
		if errors.Is(err, errUnusableName) {
			// A real server may list an entry whose name this client cannot represent. Leaving that one
			// entry out is safer than refusing the whole folder. Entries outside the root still fail.
			continue
		}
		if err != nil {
			return nil, err
		}
		if isRoot {
			if folder != "" {
				return nil, ErrMalformedResponse
			}
			continue
		}
		if entry.Locator == folder {
			if entry.Kind != "folder" {
				return nil, ErrMalformedResponse
			}
			continue
		}
		child := entry.Locator
		if folder != "" {
			prefix := folder + "/"
			if !strings.HasPrefix(child, prefix) {
				return nil, ErrMalformedResponse
			}
			child = strings.TrimPrefix(child, prefix)
		}
		if child == "" || strings.Contains(child, "/") {
			return nil, ErrMalformedResponse
		}
		entry.Name = child
		if _, exists := seen[entry.Locator]; exists {
			return nil, ErrMalformedResponse
		}
		seen[entry.Locator] = struct{}{}
		entries = append(entries, entry)
	}
	if len(entries) > MaxListEntries {
		return nil, ErrListingTooLarge
	}
	sortEntries(entries)
	return entries, nil
}

// parseXMLTree rejects DTDs, processing instructions and XML deeper or larger
// than the fixed parser ceilings.
func parseXMLTree(data []byte) (*xmlNode, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	var root *xmlNode
	var stack []*xmlNode
	nodes := 0
	for {
		token, err := decoder.Token()
		if err != nil {
			if errors.Is(err, io.EOF) && len(stack) == 0 && root != nil {
				return root, nil
			}
			return nil, ErrMalformedResponse
		}
		switch value := token.(type) {
		case xml.StartElement:
			nodes++
			if nodes > maxXMLNodes || len(stack) >= maxXMLDepth {
				return nil, ErrListingTooLarge
			}
			node := &xmlNode{name: value.Name}
			if len(stack) == 0 {
				if root != nil {
					return nil, ErrMalformedResponse
				}
				root = node
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, node)
			}
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != value.Name {
				return nil, ErrMalformedResponse
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 {
				if strings.TrimSpace(string(value)) != "" {
					return nil, ErrMalformedResponse
				}
				continue
			}
			_, _ = stack[len(stack)-1].text.Write(value)
		case xml.Directive:
			return nil, ErrMalformedResponse
		case xml.ProcInst:
			if root != nil || strings.ToLower(value.Target) != "xml" {
				return nil, ErrMalformedResponse
			}
		}
	}
}

// parseResponse validates one multistatus response and its successful properties.
func parseResponse(node *xmlNode, requestURL string, root *url.URL, rootPath string) (Entry, bool, error) {
	href, ok := singleText(node, davNamespace, "href")
	if !ok || href == "" {
		return Entry{}, false, ErrMalformedResponse
	}
	if status, present, valid := optionalText(node, davNamespace, "status"); !valid {
		return Entry{}, false, ErrMalformedResponse
	} else if present {
		code, valid := parseStatus(status)
		if !valid {
			return Entry{}, false, ErrMalformedResponse
		}
		if code < 200 || code >= 300 {
			return Entry{}, false, statusError(code)
		}
	}

	type propertyValue struct {
		value string
		seen  bool
	}
	var (
		resourceType propertyValue
		contentSize  propertyValue
		lastModified propertyValue
		etag         propertyValue
	)
	for _, propstat := range namedChildren(node, davNamespace, "propstat") {
		status, ok := singleText(propstat, davNamespace, "status")
		if !ok {
			return Entry{}, false, ErrMalformedResponse
		}
		code, ok := parseStatus(status)
		if !ok {
			return Entry{}, false, ErrMalformedResponse
		}
		if code < 200 || code >= 300 {
			continue
		}
		props, ok := singleChild(propstat, davNamespace, "prop")
		if !ok {
			return Entry{}, false, ErrMalformedResponse
		}
		for _, property := range props.children {
			var target *propertyValue
			switch {
			case property.name.Space == davNamespace && property.name.Local == "resourcetype":
				target = &resourceType
			case property.name.Space == davNamespace && property.name.Local == "getcontentlength":
				target = &contentSize
			case property.name.Space == davNamespace && property.name.Local == "getlastmodified":
				target = &lastModified
			case property.name.Space == davNamespace && property.name.Local == "getetag":
				target = &etag
			default:
				continue
			}
			if target.seen {
				return Entry{}, false, ErrMalformedResponse
			}
			target.seen = true
			target.value = strings.TrimSpace(property.text.String())
			if property.name.Local == "resourcetype" {
				for _, child := range property.children {
					if child.name.Space == davNamespace && child.name.Local == "collection" {
						if target.value == "collection" {
							return Entry{}, false, ErrMalformedResponse
						}
						target.value = "collection"
					}
				}
			} else if len(property.children) != 0 {
				return Entry{}, false, ErrMalformedResponse
			}
		}
	}
	if !resourceType.seen {
		return Entry{}, false, ErrMalformedResponse
	}
	relative, err := resolveHref(href, requestURL, root, rootPath)
	if err != nil {
		return Entry{}, false, err
	}
	if relative == "" {
		if resourceType.value != "collection" {
			return Entry{}, false, ErrMalformedResponse
		}
		return Entry{}, true, nil
	}
	name := relative
	if lastSeparator := strings.LastIndexByte(name, '/'); lastSeparator >= 0 {
		name = name[lastSeparator+1:]
	}
	kind := "file"
	if resourceType.value == "collection" {
		kind = "folder"
	}

	entry := Entry{Locator: relative, Name: name, Kind: kind}
	if contentSize.seen && contentSize.value != "" {
		size, ok := parseDecimal(contentSize.value)
		if !ok {
			return Entry{}, false, ErrMalformedResponse
		}
		// Many servers report a size for folders too. A folder has no file size, so it is dropped.
		if kind == "file" {
			entry.Size = &size
		}
	}
	if lastModified.seen && lastModified.value != "" {
		if modified, err := http.ParseTime(lastModified.value); err == nil {
			entry.ModifiedAt = modified.UTC().Format(time.RFC3339)
		}
	}
	if etag.seen {
		entry.ETag = responseETag(etag.value)
		if entry.ETag == "" {
			return Entry{}, false, ErrMalformedResponse
		}
	}
	return entry, false, nil
}

// resolveHref requires an href to resolve to the same approved HTTPS origin
// and a direct child path under the configured root.
func resolveHref(href, requestURL string, root *url.URL, rootPath string) (string, error) {
	reference, err := url.Parse(strings.TrimSpace(href))
	if err != nil || reference.User != nil || reference.Fragment != "" ||
		reference.RawQuery != "" || reference.ForceQuery {
		return "", ErrMalformedResponse
	}
	request, err := url.Parse(requestURL)
	if err != nil {
		return "", ErrMalformedResponse
	}
	resolved := request.ResolveReference(reference)
	if resolved.User != nil || resolved.Fragment != "" || resolved.RawQuery != "" ||
		resolved.ForceQuery || !remoteOriginMatches(root, resolved) {
		return "", ErrMalformedResponse
	}
	path, ok := safeResponsePath(resolved)
	if !ok {
		// The entry is inside the server and the root by its decoded path but its name has a
		// character this client refuses (a control or invisible format character, or a literal
		// percent escape). It is skipped; anything that could climb out of the root stays an
		// error. Dot segments are compared as whole segments, so an ordinary name that merely
		// contains two dots is still skipped while real traversal fails the listing.
		decoded := resolved.Path
		if pathWithinRoot(decoded, rootPath) && !hasDotSegment(decoded) &&
			!strings.Contains(strings.ToLower(resolved.EscapedPath()), "%2f") &&
			!strings.Contains(strings.ToLower(resolved.EscapedPath()), "%5c") {
			return "", errUnusableName
		}
		return "", ErrMalformedResponse
	}
	if !pathWithinRoot(path, rootPath) {
		return "", ErrMalformedResponse
	}
	rootComparable := strings.TrimSuffix(rootPath, "/")
	pathComparable := strings.TrimSuffix(path, "/")
	if pathComparable == rootComparable {
		return "", nil
	}
	prefix := rootComparable + "/"
	if rootComparable == "" {
		prefix = "/"
	}
	if !strings.HasPrefix(path, prefix) {
		return "", ErrMalformedResponse
	}
	relative := strings.TrimSuffix(strings.TrimPrefix(path, prefix), "/")
	if relative == "" {
		return "", nil
	}
	if _, err := validateRelativePath(relative, false); err != nil {
		return "", errUnusableName
	}
	return relative, nil
}

// safeResponsePath rejects encoded separators, dot segments and nested escapes.
func safeResponsePath(u *url.URL) (string, bool) {
	path := u.Path
	if path == "" {
		path = "/"
	}
	if len(path) > httpegress.MaxURLBytes || !strings.HasPrefix(path, "/") {
		return "", false
	}
	escaped := u.EscapedPath()
	if escaped == "" {
		escaped = "/"
	}
	for _, rawSegment := range strings.Split(escaped, "/") {
		segment, err := url.PathUnescape(rawSegment)
		if err != nil || segment == "." || segment == ".." ||
			strings.ContainsAny(segment, "/\\") || hasControl(segment) ||
			hasPercentEscape(segment) {
			return "", false
		}
	}
	return path, true
}

// hasDotSegment reports whether a decoded path contains a whole "." or ".."
// segment, the only segment form that can climb out of the configured root once
// the URL is decoded. A name that merely contains two dots inside one segment
// is not a dot segment and stays skippable.
func hasDotSegment(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

// pathWithinRoot checks a path-segment boundary rather than a textual prefix.
func pathWithinRoot(path, root string) bool {
	if root == "/" {
		return strings.HasPrefix(path, "/")
	}
	root = strings.TrimSuffix(root, "/")
	return path == root || strings.HasPrefix(path, root+"/")
}

// remoteOriginMatches compares canonical origins, including default ports.
func remoteOriginMatches(base, candidate *url.URL) bool {
	if base == nil || candidate == nil || !strings.EqualFold(candidate.Scheme, base.Scheme) ||
		canonicalURLHost(base.Hostname()) != canonicalURLHost(candidate.Hostname()) {
		return false
	}
	return effectivePort(base) == effectivePort(candidate)
}

// canonicalURLHost normalizes IP literals and DNS case for origin comparisons.
func canonicalURLHost(host string) string {
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Unmap().String()
	}
	return strings.ToLower(host)
}

// effectivePort returns an explicit HTTPS port or its standard default.
func effectivePort(u *url.URL) string {
	if u.Port() != "" {
		return u.Port()
	}
	return "443"
}

// singleChild returns exactly one direct child with the requested expanded name.
func singleChild(parent *xmlNode, namespace, local string) (*xmlNode, bool) {
	var found *xmlNode
	for _, child := range parent.children {
		if child.name.Space == namespace && child.name.Local == local {
			if found != nil {
				return nil, false
			}
			found = child
		}
	}
	return found, found != nil
}

// singleText returns one leaf element's trimmed text.
func singleText(parent *xmlNode, namespace, local string) (string, bool) {
	child, ok := singleChild(parent, namespace, local)
	if !ok || len(child.children) != 0 {
		return "", false
	}
	return strings.TrimSpace(child.text.String()), true
}

// optionalText distinguishes an absent field from a malformed or duplicate field.
func optionalText(parent *xmlNode, namespace, local string) (string, bool, bool) {
	count := 0
	var value string
	for _, child := range parent.children {
		if child.name.Space == namespace && child.name.Local == local {
			count++
			if len(child.children) != 0 {
				return "", true, false
			}
			value = strings.TrimSpace(child.text.String())
		}
	}
	if count > 1 {
		return "", true, false
	}
	return value, count == 1, true
}

// namedChildren returns direct children matching one expanded XML name.
func namedChildren(parent *xmlNode, namespace, local string) []*xmlNode {
	var result []*xmlNode
	for _, child := range parent.children {
		if child.name.Space == namespace && child.name.Local == local {
			result = append(result, child)
		}
	}
	return result
}

// parseStatus extracts the numeric code from a DAV HTTP status line.
func parseStatus(value string) (int, bool) {
	fields := strings.Fields(value)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return 0, false
	}
	code64, ok := parseDecimal(fields[1])
	return int(code64), ok && code64 >= 100 && code64 <= 599
}

// sortEntries orders a shallow page deterministically without claiming server order.
func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		left, right := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if left == right {
			return entries[i].Name < entries[j].Name
		}
		return left < right
	})
}

// errUnusableName marks a listed entry inside the root whose name is not a path this client can use.
var errUnusableName = errors.New("filesdav: unsupported entry name")
