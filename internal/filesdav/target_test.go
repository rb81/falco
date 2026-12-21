// This file tests canonical WebDAV target inspection without making a network request.
package filesdav

import (
	"errors"
	"falco/internal/files"
	"testing"

	"falco/internal/httpegress"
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

// TestTargetPolicyAcceptsUserFolders checks a Nextcloud-style collection with an
// address in its path is accepted and keeps its spelling.
func TestTargetPolicyAcceptsUserFolders(t *testing.T) {
	spec, err := (TargetPolicy{}).InspectTarget(map[string]any{"root_url": "https://cloud.example.com/remote.php/dav/files/alice@example.com/"})
	if err != nil || spec.Root != "/remote.php/dav/files/alice@example.com" {
		t.Fatalf("user folder target = %#v, %v", spec, err)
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

// TestBackendAcceptsUserFolderRoot checks the backend itself (not just target
// inspection) takes a root with an address in its path.
func TestBackendAcceptsUserFolderRoot(t *testing.T) {
	client, err := httpegress.NewWithOptions([]httpegress.Destination{{Hostname: "cloud.example.com", Port: 443}}, httpegress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(client, "https://cloud.example.com/remote.php/dav/files/alice@example.com/", Credentials{})
	if err != nil {
		t.Fatalf("root with an address was refused: %v", err)
	}
	defer b.Close()
	if b.rootPath != "/remote.php/dav/files/alice@example.com" {
		t.Fatalf("root path = %q", b.rootPath)
	}
}

// TestTargetPolicyForgivesTypedAddress checks that a bare host or pasted https address works and http is explained.
func TestTargetPolicyForgivesTypedAddress(t *testing.T) {
	for _, in := range []string{"webdav.example.com", " https://webdav.example.com/ ", "HTTPS://webdav.example.com"} {
		spec, err := (TargetPolicy{}).InspectTarget(map[string]any{"root_url": in})
		if err != nil || spec.Endpoint != "https://webdav.example.com:443" || spec.Root != "/" {
			t.Fatalf("%q: %+v %v", in, spec, err)
		}
	}
	spec, err := (TargetPolicy{}).InspectTarget(map[string]any{"root_url": "webdav.example.com/Files/"})
	if err != nil || spec.Root != "/Files" {
		t.Fatalf("folder: %+v %v", spec, err)
	}
	_, err = (TargetPolicy{}).InspectTarget(map[string]any{"root_url": "http://webdav.example.com"})
	var reason *files.SettingError
	if !errors.As(err, &reason) {
		t.Fatalf("http should give a setting reason, got %v", err)
	}
}
