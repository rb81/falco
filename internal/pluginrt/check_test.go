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

// TestCheckSourceRefusesForgedLoadSuccess verifies the load check no longer
// trusts error text: a plugin that throws the old "missing operation" sentence
// at load time fails, and one that collides with the reserved check operation
// name fails closed as a duplicate export.
func TestCheckSourceRefusesForgedLoadSuccess(t *testing.T) {
	eng := newTestEngine(t)
	ctx := context.Background()
	for name, code := range map[string]string{
		"forged missing-operation text": `throw new Error("plugin operation is missing or not a function");`,
		"reserved name collision":       `export function falco_load_check() { return { ok: true }; }`,
	} {
		if err := CheckSource(ctx, eng, code); !errors.Is(err, ErrNotLoadable) {
			t.Errorf("%s: got %v, want ErrNotLoadable", name, err)
		}
	}
	// A clean plugin still passes through the postlude operation.
	if err := CheckSource(ctx, eng, "export default { async run() { return 1; } };"); err != nil {
		t.Errorf("clean plugin refused: %v", err)
	}
}

// TestCheckModuleRefusesForgedRegistration verifies the module check cannot be
// fooled by writing the registration flag directly or replacing FalcoVoice:
// both globals are installed non-writable, so the module can only register
// through the function the frame offers too.
func TestCheckModuleRefusesForgedRegistration(t *testing.T) {
	eng := newTestEngine(t)
	ctx := context.Background()
	for name, code := range map[string]string{
		"direct flag write": `globalThis.__falcoModuleCheckRegistered = {
  kind: "tts", async init() {}, async speak() {},
};`,
		"replace FalcoVoice": `globalThis.FalcoVoice = { register(m) { globalThis.__falcoModuleCheckRegistered = m; } };
FalcoVoice.register({ kind: "tts", async init() {}, async speak() {} });`,
	} {
		if err := CheckModule(ctx, eng, code, "tts"); !errors.Is(err, ErrNotLoadable) {
			t.Errorf("%s: got %v, want ErrNotLoadable", name, err)
		}
	}
	// Registering through the offered function still works.
	tts := `FalcoVoice.register({ kind: "tts", async init({ base }) {}, async speak({ text }) {} });`
	if err := CheckModule(ctx, eng, tts, "tts"); err != nil {
		t.Errorf("honest registration refused: %v", err)
	}
}
