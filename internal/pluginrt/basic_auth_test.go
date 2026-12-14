// This file tests the HTTP Basic option of secret headers.
package pluginrt

import (
	"errors"
	"testing"
)

// TestBasicSecretHeader checks the core builds the Basic credential itself and
// refuses malformed user names or mixed options.
func TestBasicSecretHeader(t *testing.T) {
	dest := ApprovedDestination{Scheme: "https", Hostname: "cal.example.com", Port: 443}
	d := &callDispatcher{call: Call{
		Permissions: Permissions{SecretBindings: []SecretBinding{{
			Setting: "password", Scheme: "https", Hostname: "cal.example.com", Port: 443, Header: "Authorization",
		}}},
		Secrets: map[string]string{"password": "pw"},
	}}
	got, err := d.resolveSecretHeader(dest, "Authorization", secretHeaderRef{Secret: "password", BasicUser: "me"})
	if err != nil || got != "Basic bWU6cHc=" {
		t.Fatalf("basic header: %q, %v", got, err)
	}
	for _, ref := range []secretHeaderRef{
		{Secret: "password", BasicUser: "a:b"},
		{Secret: "password", BasicUser: "a\nb"},
		{Secret: "password", BasicUser: "me", Prefix: "x "},
	} {
		if _, err := d.resolveSecretHeader(dest, "Authorization", ref); !errors.Is(err, ErrInvalidCall) {
			t.Fatalf("ref %+v: want ErrInvalidCall, got %v", ref, err)
		}
	}
	if _, err := d.resolveSecretHeader(dest, "X-Other", secretHeaderRef{Secret: "password", BasicUser: "me"}); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("unbound header must be denied, got %v", err)
	}
}
