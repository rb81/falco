// This file tests the load check used before a user-added plugin is installed.
package pluginrt

import (
	"context"
	"errors"
	"testing"
)

// TestCheckSource covers valid code, a syntax error, a load-time exception,
// a missing import and a plugin that never finishes loading.
func TestCheckSource(t *testing.T) {
	eng := newTestEngine(t)
	ctx := context.Background()
	if err := CheckSource(ctx, eng, "export async function run() { return 1 }"); err != nil {
		t.Fatalf("valid plugin: %v", err)
	}
	for name, code := range map[string]string{
		"syntax":    "export const x = ;",
		"exception": "throw new Error('boom')",
		"import":    "import x from 'y';",
		"loop":      "while (true) {}",
	} {
		if err := CheckSource(ctx, eng, code); !errors.Is(err, ErrNotLoadable) {
			t.Errorf("%s: got %v, want ErrNotLoadable", name, err)
		}
	}
}
