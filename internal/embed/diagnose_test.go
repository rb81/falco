// This file tests the explanation of engine start failures.
package embed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExplainStartFailure checks the messages for a missing file, a file that
// is not a program, and (with a real engine) a missing shared library.
func TestExplainStartFailure(t *testing.T) {
	dir := t.TempDir()
	if got := explainStartFailure(filepath.Join(dir, "none")); !strings.Contains(got, "not at") {
		t.Fatalf("missing file: %q", got)
	}
	text := filepath.Join(dir, "text")
	if err := os.WriteFile(text, []byte("not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := explainStartFailure(text); !strings.Contains(got, "not a program") {
		t.Fatalf("not an ELF: %q", got)
	}
	real := os.Getenv("FALCO_TEST_LLAMA")
	if real == "" {
		return
	}
	if got := explainStartFailure(real); got != "" {
		t.Fatalf("a working engine should have nothing to report, got %q", got)
	}
	// Copy the program without its libraries: they must be reported as missing.
	data, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	lonely := filepath.Join(dir, "llama-server")
	if err := os.WriteFile(lonely, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := explainStartFailure(lonely); !strings.Contains(got, "shared libraries") || !strings.Contains(got, "libllama") {
		t.Fatalf("missing libraries: %q", got)
	}
}
