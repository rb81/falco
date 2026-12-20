// This file tests SFTP target inspection and explicit jail requirements.
package filesftp

import (
	"errors"
	"testing"
)

const targetTestFingerprint = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// TestTargetPolicyCanonicalizesAndBindsTheConfirmedAccountRoot checks target identity fields.
func TestTargetPolicyCanonicalizesAndBindsTheConfirmedAccountRoot(t *testing.T) {
	policy := TargetPolicy{}
	spec, err := policy.InspectTarget(map[string]any{
		"host": "SFTP.Example.COM", "port": float64(22),
		"root": "/srv/account/docs", "server_root": "/srv/account",
		"host_key_sha256": targetTestFingerprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Endpoint != "sftp.example.com:22" || spec.Root != "/srv/account/docs" ||
		spec.ServerRoot != "/srv/account" || spec.HostKeyPin != targetTestFingerprint ||
		!spec.NonAtomicMutations {
		t.Fatalf("canonical SFTP target = %#v", spec)
	}
	if !policy.RequiresServerRootConfirmation() {
		t.Fatal("SFTP must require explicit server-root confirmation")
	}
}

// TestTargetPolicyRejectsUnconfirmedOrAmbiguousSFTPCoordinates keeps jail and pin scope exact.
func TestTargetPolicyRejectsUnconfirmedOrAmbiguousSFTPCoordinates(t *testing.T) {
	base := map[string]any{
		"host": "sftp.example.com", "port": float64(22),
		"root": "/srv/account/docs", "server_root": "/srv/account",
		"host_key_sha256": targetTestFingerprint,
	}
	for name, mutate := range map[string]func(map[string]any){
		"root escapes account root": func(settings map[string]any) { settings["root"] = "/srv/other" },
		"noncanonical path":         func(settings map[string]any) { settings["root"] = "/srv/account/../other" },
		"invalid pin":               func(settings map[string]any) { settings["host_key_sha256"] = "SHA256:bad" },
		"fractional port":           func(settings map[string]any) { settings["port"] = float64(22.5) },
		"single-label host":         func(settings map[string]any) { settings["host"] = "fileserver" },
	} {
		t.Run(name, func(t *testing.T) {
			settings := make(map[string]any, len(base))
			for key, value := range base {
				settings[key] = value
			}
			mutate(settings)
			if _, err := (TargetPolicy{}).InspectTarget(settings); !errors.Is(err, ErrEndpointDenied) {
				t.Fatalf("invalid target error = %v", err)
			}
		})
	}
}
