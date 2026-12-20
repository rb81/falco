// This file tests canonical WebDAV target inspection without making a network request.
package filesdav

import (
	"errors"
	"testing"
)

// TestTargetPolicyReturnsCanonicalOriginAndCollection keeps aliases out of persistent grants.
func TestTargetPolicyReturnsCanonicalOriginAndCollection(t *testing.T) {
	policy := TargetPolicy{}
	spec, err := policy.InspectTarget(map[string]any{"root_url": "HTTPS://Example.COM/dav/library/"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Endpoint != "https://example.com:443" || spec.Root != "/dav/library" ||
		spec.ServerRoot != "" || spec.HostKeyPin != "" {
		t.Fatalf("canonical WebDAV target = %#v", spec)
	}
	if policy.RequiresServerRootConfirmation() {
		t.Fatal("WebDAV must not claim server-side confinement")
	}
}

// TestTargetPolicyRejectsAmbiguousCollectionURLs prevents grants for URL aliases.
func TestTargetPolicyRejectsAmbiguousCollectionURLs(t *testing.T) {
	for _, root := range []string{
		"http://example.com/dav",
		"https://user@example.com/dav",
		"https://example.com/dav?query=1",
		"https://example.com/dav#fragment",
		"https://example.com/dav%2flibrary",
		"https://example.com/dav/../other",
		"https://example.com/dav//library",
		"https://example.com:0/dav",
		"https://example.com/dav with space",
	} {
		t.Run(root, func(t *testing.T) {
			if _, err := (TargetPolicy{}).InspectTarget(map[string]any{"root_url": root}); err == nil {
				t.Fatal("ambiguous target was accepted")
			}
		})
	}
	if _, err := (TargetPolicy{}).InspectTarget(map[string]any{"root_url": 1}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("non-text root error = %v", err)
	}
}
