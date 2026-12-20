// This file tests the per-adapter access levels.
package pluginmeta

import (
	"strings"
	"testing"
)

// TestAccessLevels checks that calendar and files levels grow in access and that
// adapters without levels deny everything.
func TestAccessLevels(t *testing.T) {
	if got := DefaultAccess("calendar"); got != AccessRead {
		t.Fatalf("default = %q, want the least access", got)
	}
	if got := DefaultAccess("files"); got != AccessRead {
		t.Fatalf("files default = %q, want the least access", got)
	}
	for _, c := range []struct {
		level, class string
		want         bool
	}{
		{AccessRead, ClassRead, true},
		{AccessRead, ClassWrite, false},
		{AccessRead, ClassDelete, false},
		{AccessReadWrite, ClassWrite, true},
		{AccessReadWrite, ClassDelete, false},
		{AccessFull, ClassDelete, true},
		{"unknown", ClassRead, false},
		{AccessRead, "unknown", false},
	} {
		if got := AccessAllows("calendar", c.level, c.class); got != c.want {
			t.Errorf("AccessAllows(calendar, %q, %q) = %v, want %v", c.level, c.class, got, c.want)
		}
	}
	for _, adapter := range []string{"mcp", "inference", "nope"} {
		if AccessLevels(adapter) != nil || DefaultAccess(adapter) != "" ||
			ValidAccess(adapter, AccessRead) || AccessAllows(adapter, AccessFull, ClassRead) {
			t.Errorf("adapter %q must have no access levels", adapter)
		}
	}
	for _, tc := range []struct {
		level, class string
		want         bool
	}{
		{AccessRead, ClassRead, true},
		{AccessRead, ClassWrite, false},
		{AccessReadWrite, ClassWrite, true},
		{AccessReadWrite, ClassDelete, false},
		{AccessFull, ClassDelete, true},
	} {
		if got := AccessAllows("files", tc.level, tc.class); got != tc.want {
			t.Errorf("AccessAllows(files, %q, %q) = %v, want %v", tc.level, tc.class, got, tc.want)
		}
	}
}

// TestAccessLevelsAreCopies makes sure callers cannot widen a level.
func TestAccessLevelsAreCopies(t *testing.T) {
	AccessLevels("calendar")[0].Allows[0] = ClassDelete
	if AccessAllows("calendar", AccessRead, ClassDelete) {
		t.Fatal("changing the returned slice must not change the table")
	}
}

// TestLevelBasedAdapterAccepted checks front matter accepts files without granting helpers.
func TestLevelBasedAdapterAccepted(t *testing.T) {
	src := plugin("id: cal\nname: Cal\nversion: 1.0.0\nadapter: calendar\npurpose: Test.\npermissions:\n  helpers: [log]\n")
	if _, err := Parse(strings.NewReader(src)); err != nil {
		t.Fatal(err)
	}
	files := plugin("id: files-local\nname: Files\nversion: 1.0.0\nadapter: files\npurpose: Browse managed files.\npermissions: {}\n")
	if _, err := Parse(strings.NewReader(files)); err != nil {
		t.Fatal(err)
	}
}

// TestFilesMetadataRejectsBroadCapabilities keeps the files plugin contract from granting raw or socket access.
func TestFilesMetadataRejectsBroadCapabilities(t *testing.T) {
	base := "id: files-local\nname: Files\nversion: 1.0.0\nadapter: files\npurpose: Browse files.\n"
	for name, permissions := range map[string]string{
		"tcp helper": "permissions:\n  helpers: [tcp]\n",
		"socket":     "permissions:\n  helpers: [tcp]\n  sockets:\n    - name: ssh\n      host_setting: host\n      port_setting: port\n      security_setting: security\n",
		"raw secret": "permissions:\n  raw_secrets: [password]\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(base + permissions))); err == nil {
				t.Fatal("expected broad files capability to be rejected")
			}
		})
	}
}
