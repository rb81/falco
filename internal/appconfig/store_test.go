// These tests verify role models, worker model presets, catalog cache and runtime limits.
package appconfig

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"falco/internal/storage"
)

// TestAppConfigLifecycle verifies role models, worker models, catalog cache and runtime settings.
func TestAppConfigLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	digest := sha256.Sum256([]byte("js"))
	if _, err := db.Exec(`
		INSERT INTO plugins VALUES('openai', '1.0.0', 'inference', ?, '//', '{}', 1, '2026-01-01T00:00:00Z');
		INSERT INTO plugins VALUES('mcp', '1.0.0', 'mcp', ?, '//', '{}', 1, '2026-01-01T00:00:00Z');
		INSERT INTO plugin_instances VALUES('prov-1', 'openai', '1.0.0', 'Provider 1', 1, 1, '{}', ?, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO plugin_instances VALUES('mcp-1', 'mcp', '1.0.0', 'Exa', 1, 0, '{}', ?, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
		digest[:], digest[:], digest[:], digest[:]); err != nil {
		t.Fatal(err)
	}

	store := NewStore(db)

	// Reject binding a role to an MCP instance instead of an inference instance.
	if err := store.SetRole(ctx, RoleModel{Role: RoleOrchestrator, InstanceID: "mcp-1", Model: "m", Stream: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for non-inference instance, got %v", err)
	}

	// Streaming can be enabled or disabled per role.
	if err := store.SetRole(ctx, RoleModel{Role: RoleOrchestrator, InstanceID: "prov-1", Model: "gpt-5", Stream: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRole(ctx, RoleModel{Role: RoleWorker, InstanceID: "prov-1", Model: "gpt-5-mini", Stream: false}); err != nil {
		t.Fatal(err)
	}
	orch, err := store.GetRole(ctx, RoleOrchestrator)
	if err != nil || !orch.Stream || orch.Model != "gpt-5" {
		t.Fatalf("unexpected orchestrator role: %+v (%v)", orch, err)
	}
	wrk, err := store.GetRole(ctx, RoleWorker)
	if err != nil || wrk.Stream || wrk.Model != "gpt-5-mini" {
		t.Fatalf("unexpected worker role: %+v (%v)", wrk, err)
	}

	// Worker model presets resolve by name or fall back to first entry.
	if err := store.PutWorkerModel(ctx, WorkerModel{
		Name: "fast", SortOrder: 1, InstanceID: "prov-1", Model: "m-fast", Capabilities: []string{"text"}, Stream: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutWorkerModel(ctx, WorkerModel{
		Name: "deep", SortOrder: 2, InstanceID: "prov-1", Model: "m-deep", Capabilities: []string{"text"}, Stream: true,
	}); err != nil {
		t.Fatal(err)
	}
	def, err := store.ResolveWorkerModel(ctx, "")
	if err != nil || def.Name != "fast" {
		t.Fatalf("expected first worker model 'fast', got %+v (%v)", def, err)
	}
	deep, err := store.ResolveWorkerModel(ctx, "deep")
	if err != nil || deep.Model != "m-deep" {
		t.Fatalf("expected 'deep', got %+v (%v)", deep, err)
	}

	// OpenRouter catalog cache round-trip.
	if err := store.SaveCatalog(ctx, "openrouter", json.RawMessage(`[{"id":"openai/gpt-5"}]`)); err != nil {
		t.Fatal(err)
	}
	cat, err := store.GetCatalog(ctx, "openrouter")
	if err != nil || string(cat.Models) != `[{"id":"openai/gpt-5"}]` {
		t.Fatalf("unexpected catalog: %+v (%v)", cat, err)
	}

	// Runtime settings defaults and validation bounds.
	rs, err := store.GetRuntimeSettings(ctx)
	if err != nil || rs.DefaultWorkerToolCalls != 20 || rs.DefaultWorkerSeconds != 600 || rs.PruneTriggerPercent != 80 {
		t.Fatalf("unexpected default runtime settings: %+v (%v)", rs, err)
	}
	rs.PruneTargetPercent = 90 // >= trigger must fail
	if err := store.SetRuntimeSettings(ctx, rs); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for target >= trigger, got %v", err)
	}
	rs.PruneTargetPercent = 55
	rs.DefaultWorkerToolCalls = 30
	if err := store.SetRuntimeSettings(ctx, rs); err != nil {
		t.Fatal(err)
	}
	saved, err := store.GetRuntimeSettings(ctx)
	if err != nil || saved.PruneTargetPercent != 55 || saved.DefaultWorkerToolCalls != 30 {
		t.Fatalf("unexpected saved runtime settings: %+v (%v)", saved, err)
	}
}

// TestWorkerModelModeAndNotes checks that presets default to agent mode, that
// one-shot mode and notes round-trip, that bad values are refused and that
// deleting a preset removes its extras.
func TestWorkerModelModeAndNotes(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "mode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	digest := sha256.Sum256([]byte("js"))
	if _, err := db.Exec(`INSERT INTO plugins VALUES('openai', '1.0.0', 'inference', ?, '//', '{}', 1, '2026-01-01T00:00:00Z');
		INSERT INTO plugin_instances VALUES('prov-1', 'openai', '1.0.0', 'Provider 1', 1, 1, '{}', ?, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
		digest[:], digest[:]); err != nil {
		t.Fatal(err)
	}
	store := NewStore(db)
	base := WorkerModel{Name: "plain", InstanceID: "prov-1", Model: "m", Capabilities: []string{"text"}, Stream: true}
	if err := store.PutWorkerModel(ctx, base); err != nil {
		t.Fatal(err)
	}
	one := base
	one.Name, one.Mode, one.Notes, one.SortOrder = "search", ModeOneShot, "Answers in one go.", 1
	if err := store.PutWorkerModel(ctx, one); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ResolveWorkerModel(ctx, "plain"); got.Mode != ModeAgent || got.Notes != "" {
		t.Fatalf("default mode: %+v", got)
	}
	if got, _ := store.ResolveWorkerModel(ctx, "search"); got.Mode != ModeOneShot || got.Notes != "Answers in one go." {
		t.Fatalf("one-shot preset: %+v", got)
	}
	one.Name, one.Structured = "forced", StructuredOff
	if err := store.PutWorkerModel(ctx, one); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ResolveWorkerModel(ctx, "forced"); got.Structured != StructuredOff {
		t.Fatalf("structured setting: %+v", got)
	}
	if got, _ := store.ResolveWorkerModel(ctx, "plain"); got.Structured != StructuredAuto {
		t.Fatalf("default structured setting: %+v", got)
	}
	bad := one
	bad.Structured = "sometimes"
	if err := store.PutWorkerModel(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown structured setting should be invalid: %v", err)
	}
	bad = one
	bad.Mode = "bogus"
	if err := store.PutWorkerModel(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown mode should be invalid: %v", err)
	}
	if err := store.DeleteWorkerModel(ctx, "search"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM worker_model_extras WHERE name = 'search'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("extras left behind: %d %v", n, err)
	}
}

// TestMediaPresetRules checks image and audio presets must be one-shot and
// (the web layer limits the names to text, image and audio).
func TestMediaPresetRules(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	digest := sha256.Sum256([]byte("js"))
	if _, err := db.Exec(`
		INSERT INTO plugins VALUES('openai', '1.0.0', 'inference', ?, '//', '{}', 1, '2026-01-01T00:00:00Z');
		INSERT INTO plugin_instances VALUES('prov-1', 'openai', '1.0.0', 'Provider 1', 1, 1, '{}', ?, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
		digest[:], digest[:]); err != nil {
		t.Fatal(err)
	}
	store := NewStore(db)
	put := func(caps []string, mode string) error {
		return store.PutWorkerModel(ctx, WorkerModel{Name: "m", InstanceID: "prov-1", Model: "x", Capabilities: caps, Mode: mode})
	}
	if err := put([]string{"image"}, ModeOneShot); err != nil {
		t.Fatalf("one-shot image refused: %v", err)
	}
	if err := put([]string{"text", "audio"}, ModeOneShot); err != nil {
		t.Fatalf("one-shot audio refused: %v", err)
	}
	if err := put([]string{"image"}, ModeAgent); !errors.Is(err, ErrInvalid) {
		t.Fatalf("agent-mode image accepted: %v", err)
	}
	if !ProducesOutput([]string{"image"}) || ProducesOutput([]string{"embeddings"}) {
		t.Fatal("ProducesOutput wrong")
	}
}

// TestWorkerInputsAndGeneralWorker checks input types round-trip (text first,
// bad lists refused), and that the built-in general worker is always
// available, resolves by name, is replaceable and never becomes the default
// while a real preset exists.
func TestWorkerInputsAndGeneralWorker(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "inputs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	digest := sha256.Sum256([]byte("js"))
	if _, err := db.Exec(`INSERT INTO plugins VALUES('openai', '1.0.0', 'inference', ?, '//', '{}', 1, '2026-01-01T00:00:00Z');
		INSERT INTO plugin_instances VALUES('prov-1', 'openai', '1.0.0', 'Provider 1', 1, 1, '{}', ?, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
		digest[:], digest[:]); err != nil {
		t.Fatal(err)
	}
	store := NewStore(db)

	// With no presets the general worker is the only choice, but the plain
	// default lookup still reports "none" so the legacy worker role applies.
	all, err := store.AvailableWorkerModels(ctx)
	if err != nil || len(all) != 1 || all[0].Name != GeneralWorker || !all[0].Inherit {
		t.Fatalf("available with no presets: %+v (%v)", all, err)
	}
	if _, err := store.ResolveWorkerModel(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty name with no presets: %v", err)
	}
	if got, err := store.ResolveWorkerModel(ctx, GeneralWorker); err != nil || !got.Inherit {
		t.Fatalf("general by name: %+v (%v)", got, err)
	}

	vision := WorkerModel{Name: "vision", InstanceID: "prov-1", Model: "m", Capabilities: []string{"text"}, Inputs: []string{"audio", "image"}}
	if err := store.PutWorkerModel(ctx, vision); err != nil {
		t.Fatal(err)
	}
	got, _ := store.ResolveWorkerModel(ctx, "vision")
	if want := []string{"text", "image", "audio"}; !slices.Equal(got.Inputs, want) {
		t.Fatalf("inputs = %v, want %v", got.Inputs, want)
	}
	plain := vision
	plain.Name, plain.Inputs = "plain", nil
	if err := store.PutWorkerModel(ctx, plain); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ResolveWorkerModel(ctx, "plain"); !slices.Equal(got.Inputs, []string{"text"}) {
		t.Fatalf("default inputs = %v", got.Inputs)
	}
	for _, bad := range [][]string{{"video"}, {"image", "image"}} {
		invalid := vision
		invalid.Name, invalid.Inputs = "bad", bad
		if err := store.PutWorkerModel(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("inputs %v should be invalid: %v", bad, err)
		}
	}

	if first, _ := store.ResolveWorkerModel(ctx, ""); first.Name != "plain" {
		t.Fatalf("default = %q, want the first real preset", first.Name)
	}
	if all, _ := store.AvailableWorkerModels(ctx); all[len(all)-1].Name != GeneralWorker {
		t.Fatalf("general should be listed last: %+v", all)
	}
	own := vision
	own.Name = GeneralWorker
	if err := store.PutWorkerModel(ctx, own); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ResolveWorkerModel(ctx, GeneralWorker); got.Inherit {
		t.Fatal("a configured preset should replace the built-in general worker")
	}
}

// TestContextWindow checks that a chosen context size is saved per provider and
// model, replaced, cleared with zero, and refused when out of range.
func TestContextWindow(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	digest := sha256.Sum256([]byte("js"))
	if _, err := db.Exec(`INSERT INTO plugins VALUES('openai', '1.0.0', 'inference', ?, '//', '{}', 1, '2026-01-01T00:00:00Z');
		INSERT INTO plugin_instances VALUES('prov-1', 'openai', '1.0.0', 'Provider 1', 1, 1, '{}', ?, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`, digest[:], digest[:]); err != nil {
		t.Fatal(err)
	}
	store := NewStore(db)
	if got, _ := store.GetContextWindow(ctx, "prov-1", "m"); got != 0 {
		t.Fatalf("unset = %d", got)
	}
	if err := store.SetContextWindow(ctx, "prov-1", "m", 131072); err != nil {
		t.Fatal(err)
	}
	if err := store.SetContextWindow(ctx, "prov-1", "m", 65536); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetContextWindow(ctx, "prov-1", "m"); got != 65536 {
		t.Fatalf("replaced = %d", got)
	}
	if err := store.SetContextWindow(ctx, "prov-1", "m", 20_000_000); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too large: %v", err)
	}
	if err := store.SetContextWindow(ctx, "nope", "m", 5000); err == nil {
		t.Fatal("an unknown provider must be refused")
	}
	if err := store.SetContextWindow(ctx, "prov-1", "m", 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetContextWindow(ctx, "prov-1", "m"); got != 0 {
		t.Fatalf("cleared = %d", got)
	}
}
