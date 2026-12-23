// This file verifies the listing skip-versus-fail boundary for unusable remote names.
package filesdav

import (
	"errors"
	"net/url"
	"testing"
)

// TestResolveHrefSkipsDotSubstringNamesAndFailsTraversal checks that a name which merely contains
// two dots next to a refused character is skipped (even under a root or folder whose own path
// contains two dots), while real dot-segment traversal and out-of-root entries still fail closed.
func TestResolveHrefSkipsDotSubstringNamesAndFailsTraversal(t *testing.T) {
	root, err := url.Parse("https://example.com/dav")
	if err != nil {
		t.Fatal(err)
	}
	requestURL := "https://example.com/dav/"

	// A name that merely contains two dots plus a refused format character is skipped.
	if _, err := resolveHref("/dav/report..final%E2%80%AE.txt", requestURL, root, "/dav"); !errors.Is(err, errUnusableName) {
		t.Fatalf("dot-substring bidi name error = %v, want errUnusableName", err)
	}

	// A configured root whose own path contains two dots does not turn odd entries fatal.
	wideRoot, err := url.Parse("https://example.com/dav..archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveHref("/dav..archive/odd%E2%80%AE.txt", "https://example.com/dav..archive/", wideRoot, "/dav..archive"); !errors.Is(err, errUnusableName) {
		t.Fatalf("odd name under dot-substring root error = %v, want errUnusableName", err)
	}

	// Real dot-segment traversal fails closed, whether encoded or cleaned by URL resolution.
	for _, href := range []string{
		"/dav/%2e%2e/secret.txt",
		"/dav/.%2e/secret.txt",
		"/dav/..%2fsecret.txt",
		"/dav/../secret.txt",
	} {
		if _, err := resolveHref(href, requestURL, root, "/dav"); !errors.Is(err, ErrMalformedResponse) {
			t.Fatalf("traversal href %q error = %v, want ErrMalformedResponse", href, err)
		}
	}

	// An odd entry outside the configured root still fails closed instead of being skipped.
	if _, err := resolveHref("/elsewhere/odd%E2%80%AE.txt", requestURL, root, "/dav"); !errors.Is(err, ErrMalformedResponse) {
		t.Fatalf("out-of-root odd name error = %v, want ErrMalformedResponse", err)
	}
}

// TestHasDotSegmentChecksWholeSegments verifies only whole dot segments count as traversal.
func TestHasDotSegmentChecksWholeSegments(t *testing.T) {
	for _, path := range []string{"/dav/../x", "/dav/./x", "/dav/a/../b", "/.."} {
		if !hasDotSegment(path) {
			t.Fatalf("hasDotSegment(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"/dav/report..final.txt", "/dav/my..folder/odd.txt", "/dav/.../x", "/dav/a.b/..x"} {
		if hasDotSegment(path) {
			t.Fatalf("hasDotSegment(%q) = true, want false", path)
		}
	}
}
