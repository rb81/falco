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

// TestCheckModule covers a module that registers as declared, and the ways a
// module can fail the check: a syntax error, a load-time exception, no
// registration, a kind that does not match the declaration, and a
// registration missing the functions its kind needs.
func TestCheckModule(t *testing.T) {
	eng := newTestEngine(t)
	ctx := context.Background()
	tts := `FalcoVoice.register({
  kind: "tts",
  async init({ base }) {},
  async speak({ text }) {},
});`
	stt := `FalcoVoice.register({
  kind: "stt",
  async init({ base }) {},
  async transcribe({ audio }) { return "hi"; },
});`
	if err := CheckModule(ctx, eng, tts, "tts"); err != nil {
		t.Errorf("valid tts module: %v", err)
	}
	if err := CheckModule(ctx, eng, stt, "stt"); err != nil {
		t.Errorf("valid stt module: %v", err)
	}
	for name, tc := range map[string]struct {
		code string
		kind string
	}{
		"syntax":        {code: "const x = ;", kind: "tts"},
		"exception":     {code: "throw new Error('boom')", kind: "tts"},
		"no register":   {code: "const x = 1;", kind: "tts"},
		"kind mismatch": {code: stt, kind: "tts"},
		"no init":       {code: `FalcoVoice.register({ kind: "tts", async speak({}) {} });`, kind: "tts"},
		"no speak":      {code: `FalcoVoice.register({ kind: "tts", async init({}) {} });`, kind: "tts"},
		"no transcribe": {code: `FalcoVoice.register({ kind: "stt", async init({}) {} });`, kind: "stt"},
	} {
		if err := CheckModule(ctx, eng, tc.code, tc.kind); !errors.Is(err, ErrNotLoadable) {
			t.Errorf("%s: got %v, want ErrNotLoadable", name, err)
		}
	}
}
