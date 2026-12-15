// This test checks that a tool approved or revoked while the app is running
// takes effect at once, without a restart.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"testing"

	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
	"falco/internal/workers"
	"falco/internal/workertools"
)

// TestToolApprovalAppliesWithoutRestart approves a tool after the runtime was
// built, syncs, and expects the dispatcher to know and approve it; then it
// revokes the tool and expects the approval to disappear again.
func TestToolApprovalAppliesWithoutRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ws, err := workers.Open(ctx, filepath.Join(dir, "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// A tool server instance that is enabled and approved by the user.
	digest := sha256.Sum256([]byte("plugin-bytes"))
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES('p', '1.0.0', 'mcp', ?, '// js', '{}', 1, '2026-01-01T00:00:00Z')`, digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest, created_at, updated_at)
		VALUES('srv', 'p', '1.0.0', 'srv', 1, 1, '{}', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, digest[:]); err != nil {
		t.Fatal(err)
	}
	policy := toolpolicy.NewStore(db)
	tool := toolpolicy.Tool{ServerID: "srv", Name: "lookup", Version: "1", Definition: json.RawMessage(`{"description":"Look up","inputSchema":{"type":"object"}}`)}
	if err := policy.RecordDiscovered(ctx, "srv", []toolpolicy.Tool{tool}); err != nil {
		t.Fatal(err)
	}

	pluginOf := func(context.Context, string) (string, error) { return "p", nil }
	rt, err := newToolRuntime(ctx, ws, nil, policy, skills.New(db), workertools.New(policy), pluginOf)
	if err != nil {
		t.Fatal(err)
	}
	alias := workertools.Alias("srv", "lookup")
	if rt.disp.HasBinding(alias) {
		t.Fatal("an unapproved tool must not be bound")
	}

	if err := policy.Approve(ctx, tool); err != nil {
		t.Fatal(err)
	}
	if err := rt.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if !rt.disp.HasBinding(alias) || !rt.approved[keyOf(tool)] {
		t.Fatal("a tool approved while running must be usable after sync")
	}

	if _, err := policy.Revoke(ctx, tool); err != nil {
		t.Fatal(err)
	}
	if err := rt.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if rt.approved[keyOf(tool)] {
		t.Fatal("a revoked tool must lose its approval after sync")
	}
}
