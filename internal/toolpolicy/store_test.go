// These tests verify SQLite persistence, auto-revocation on change and policy loading.
package toolpolicy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"falco/internal/storage"
)

func seedTestServer(t *testing.T, db *sql.DB, serverID string, enabled, digestMatch bool) {
	t.Helper()
	digest := sha256.Sum256([]byte("plugin-bytes"))
	approved := digest
	if !digestMatch {
		approved[0] ^= 0xff
	}
	_, err := db.Exec(`INSERT OR IGNORE INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES('mcp', '1.0.0', 'mcp', ?, '// js', '{}', 1, '2026-01-01T00:00:00Z')`, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest, created_at, updated_at)
		VALUES(?, 'mcp', '1.0.0', ?, ?, 1, '{}', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		serverID, serverID, enabled, approved[:])
	if err != nil {
		t.Fatal(err)
	}
}

// TestPersistentToolPolicyLifecycle checks default-deny, approval, schema-change revocation and enable gating.
func TestPersistentToolPolicyLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "policy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	seedTestServer(t, db, "exa", true, true)
	seedTestServer(t, db, "disabled-srv", false, true)
	seedTestServer(t, db, "unapproved-srv", true, false)

	store := NewStore(db)
	searchTool := Tool{
		ServerID:   "exa",
		Name:       "web_search",
		Version:    "1",
		Definition: json.RawMessage(`{"description":"Search","inputSchema":{"type":"object"}}`),
	}
	billableTool := Tool{
		ServerID:   "exa",
		Name:       "expensive_agent",
		Version:    "1",
		Definition: json.RawMessage(`{"description":"Agent","inputSchema":{"type":"object"}}`),
	}

	// Newly discovered tools start denied.
	if err := store.RecordDiscovered(ctx, "exa", []Tool{searchTool, billableTool}); err != nil {
		t.Fatal(err)
	}
	pol, err := store.LoadPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Authorize(searchTool) || pol.Authorize(billableTool) {
		t.Fatal("newly discovered tools must default to denied")
	}

	// Explicit approval enables only the approved tool.
	if err := store.Approve(ctx, searchTool); err != nil {
		t.Fatal(err)
	}
	pol, err = store.LoadPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !pol.Authorize(searchTool) || pol.Authorize(billableTool) {
		t.Fatal("unexpected policy state after approval")
	}

	// Re-discovering with identical version and definition preserves approval;
	// changing definition revokes approval automatically.
	changedSearch := Tool{
		ServerID:   "exa",
		Name:       "web_search",
		Version:    "1",
		Definition: json.RawMessage(`{"description":"Search CHANGED","inputSchema":{"type":"object"}}`),
	}
	if err := store.RecordDiscovered(ctx, "exa", []Tool{changedSearch}); err != nil {
		t.Fatal(err)
	}
	pol, err = store.LoadPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Authorize(searchTool) || pol.Authorize(changedSearch) {
		t.Fatal("changed definition did not revoke prior approval")
	}
	list, err := store.List(ctx, "exa")
	if err != nil || len(list) != 1 || list[0].Tool.Name != "web_search" || list[0].Approved {
		t.Fatalf("unexpected tool list after removal+change: %+v (%v)", list, err)
	}

	// Tools on disabled or digest-mismatched servers are excluded from LoadPolicy even if approved.
	for _, srv := range []string{"disabled-srv", "unapproved-srv"} {
		tool := Tool{ServerID: srv, Name: "fetch", Version: "1", Definition: json.RawMessage(`{"type":"object"}`)}
		if err := store.RecordDiscovered(ctx, srv, []Tool{tool}); err != nil {
			t.Fatal(err)
		}
		if err := store.Approve(ctx, tool); err != nil {
			t.Fatal(err)
		}
	}
	pol, err = store.LoadPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Authorize(Tool{ServerID: "disabled-srv", Name: "fetch", Version: "1", Definition: json.RawMessage(`{"type":"object"}`)}) ||
		pol.Authorize(Tool{ServerID: "unapproved-srv", Name: "fetch", Version: "1", Definition: json.RawMessage(`{"type":"object"}`)}) {
		t.Fatal("disabled or unapproved plugin instance tool was authorized")
	}

	// Approving an unknown tool returns ErrNotFound.
	if err := store.Approve(ctx, billableTool); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
