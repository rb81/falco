// Tests for how the plugin store treats records: the runtime gets a store
// bound to the instance across workspaces, upgrades reconcile records and ask
// before new fields become searchable, and removal leaves nothing behind.
package plugins

import (
	"context"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/pluginmeta"
	"falco/internal/records"
)

// notesPlugin builds a channel plugin whose "notes" collection has a content
// field named body and a data field named secret; tweak edits the field lines.
func notesPlugin(version, bodyClass string) string {
	return `/*
---
id: notes
name: Notes
version: ` + version + `
adapter: channel
purpose: Keep notes.
identifiers: [email]
permissions:
  helpers: [log]
records:
  notes:
    fields:
      body: { class: ` + bodyClass + `, type: string }
      secret: { class: data, type: string }
---
*/
export default {};
`
}

// recordsFixture installs the notes plugin and makes one instance of it.
func recordsFixture(t *testing.T) (*Store, *records.Store, *content.Store) {
	t.Helper()
	ctx := context.Background()
	st, _ := newPluginFixture(t)
	rs := records.New(st.db)
	st.SetRecords(rs)
	if _, err := st.InstallBuiltIn(ctx, notesPlugin("1.0.0", "content")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(ctx, CreateInstanceInput{ID: "n1", PluginID: "notes", PluginVersion: "1.0.0", Name: "N", Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	return st, rs, content.New(st.db)
}

func TestRuntimeConfigBindsRecords(t *testing.T) {
	st, _, _ := recordsFixture(t)
	ctx := context.Background()
	call, _, err := st.RuntimeConfig(records.WithWorkspace(ctx, "w1"), "n1")
	if err != nil || call.Records == nil {
		t.Fatalf("no records store: %v", err)
	}
	if err := call.Records.Put(ctx, "notes", "a", map[string]any{"body": "x"}); err != nil {
		t.Fatal(err)
	}
	// The same instance without a workspace sees the same records.
	other, _, _ := st.RuntimeConfig(ctx, "n1")
	if got, ok, err := other.Records.Get(ctx, "notes", "a"); err != nil || !ok || got["body"] != "x" {
		t.Fatalf("global call could not see workspace record: %v %v %v", got, ok, err)
	}
	// A plugin that declares no records gets no store.
	if _, err := st.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(ctx, CreateInstanceInput{ID: "inf", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "I", Enabled: true, Deletable: true,
		ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"}}); err != nil {
		t.Fatal(err)
	}
	if c, _, err := st.RuntimeConfig(ctx, "inf"); err != nil || c.Records != nil {
		t.Fatalf("inference plugin got records: %v", err)
	}
}

// TestRuntimeConfigRejectsLegacyRecords prevents silently hiding older data.
func TestRuntimeConfigRejectsLegacyRecords(t *testing.T) {
	st, rs, _ := recordsFixture(t)
	ctx := context.Background()
	schema := pluginmeta.Records{"notes": {Fields: map[string]pluginmeta.RecordField{
		"body": {Class: pluginmeta.ClassContentField, Type: pluginmeta.TypeString},
	}}}
	bound, err := rs.Bind("n1", "old-workspace", schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := bound.Put(ctx, "notes", "a", map[string]any{"body": "old data"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RuntimeConfig(ctx, "n1"); err == nil || !strings.Contains(err.Error(), "migration") {
		t.Fatalf("legacy records must be reported, got %v", err)
	}
}

// TestRuntimeConfigRejectsLegacyRecordCollisions verifies a refused migration
// leaves same-key records and their searchable copies intact in every scope.
func TestRuntimeConfigRejectsLegacyRecordCollisions(t *testing.T) {
	st, rs, c := recordsFixture(t)
	ctx := context.Background()
	schema := pluginmeta.Records{"notes": {Fields: map[string]pluginmeta.RecordField{
		"body": {Class: pluginmeta.ClassContentField, Type: pluginmeta.TypeString},
	}}}
	values := map[string]string{
		"old-workspace-a": "collisionalpha",
		"old-workspace-b": "collisionbeta",
		"":                "collisionglobal",
	}
	for workspace, body := range values {
		bound, err := rs.Bind("n1", workspace, schema)
		if err != nil {
			t.Fatal(err)
		}
		if err := bound.Put(ctx, "notes", "same-key", map[string]any{"body": body}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.RuntimeConfig(ctx, "n1"); err == nil || !strings.Contains(err.Error(), "migration") {
		t.Fatalf("colliding legacy records must fail closed, got %v", err)
	}
	var rows int
	if err := st.db.QueryRow(`SELECT count(*) FROM plugin_records WHERE instance_id = 'n1' AND id = 'same-key'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != len(values) {
		t.Fatalf("record rows after refused migration: got %d, want %d", rows, len(values))
	}
	for _, body := range values {
		hits, err := c.Search(ctx, body, content.Scope{Everywhere: true}, nil, 0, 10)
		if err != nil || len(hits) != 1 {
			t.Errorf("searchable copy %q after refused migration: %d hits, %v", body, len(hits), err)
		}
	}
}

func TestUpgradeFieldClassChange(t *testing.T) {
	st, rs, c := recordsFixture(t)
	ctx := context.Background()
	call, _, _ := st.RuntimeConfig(ctx, "n1")
	if err := call.Records.Put(ctx, "notes", "a", map[string]any{"body": "findable words", "secret": "hush"}); err != nil {
		t.Fatal(err)
	}
	found := func() int {
		hits, _ := c.Search(ctx, "findable", content.Scope{Everywhere: true}, nil, 0, 10)
		return len(hits)
	}
	// content -> data: no new permission, so the instance moves on its own and the chunks go.
	if _, err := st.InstallBuiltIn(ctx, notesPlugin("1.1.0", "data")); err != nil {
		t.Fatal(err)
	}
	if err := st.UpgradeInstances(ctx, "notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	if inst, _ := st.GetInstance(ctx, "n1"); inst.PluginVersion != "1.1.0" || found() != 0 {
		t.Fatalf("content->data: version %s, hits %d", inst.PluginVersion, found())
	}
	if call, _, _ = st.RuntimeConfig(ctx, "n1"); call.Records == nil {
		t.Fatal("no store after upgrade")
	}
	if got, _, _ := call.Records.Get(ctx, "notes", "a"); got["body"] != "findable words" {
		t.Fatalf("value lost on purge: %v", got)
	}
	// data -> content: needs the user's consent and indexes nothing until then.
	if _, err := st.InstallBuiltIn(ctx, notesPlugin("1.2.0", "content")); err != nil {
		t.Fatal(err)
	}
	if err := st.UpgradeInstances(ctx, "notes", "1.2.0"); err != nil {
		t.Fatal(err)
	}
	if inst, _ := st.GetInstance(ctx, "n1"); inst.PluginVersion != "1.1.0" || found() != 0 {
		t.Fatal("moved or indexed without consent")
	}
	pending, err := st.PendingUpgrade(ctx, "n1")
	if err != nil || pending == nil || len(pending.Additions) != 1 || !strings.Contains(pending.Additions[0], "notes.body") {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	if err := st.ApplyUpgrade(ctx, "n1", ""); err != nil {
		t.Fatal(err)
	}
	if found() != 1 {
		t.Fatal("approved upgrade did not index")
	}
	if u, _ := rs.Usage(ctx, "n1"); u.Records != 1 {
		t.Fatalf("usage: %+v", u)
	}
}

func TestInstanceDeleteAndUninstallPurgeRecords(t *testing.T) {
	for _, how := range []string{"delete instance", "uninstall"} {
		t.Run(how, func(t *testing.T) {
			st, _, c := recordsFixture(t)
			ctx := context.Background()
			call, _, _ := st.RuntimeConfig(ctx, "n1")
			if err := call.Records.Put(ctx, "notes", "a", map[string]any{"body": "findable words"}); err != nil {
				t.Fatal(err)
			}
			var err error
			if how == "uninstall" {
				err = st.Uninstall(ctx, "notes")
			} else {
				err = st.DeleteInstance(ctx, "n1")
			}
			if err != nil {
				t.Fatal(err)
			}
			if hits, _ := c.Search(ctx, "findable", content.Scope{Everywhere: true}, nil, 0, 10); len(hits) != 0 {
				t.Fatal("search copy left behind")
			}
			var n int
			if err := st.db.QueryRow(`SELECT count(*) FROM plugin_records`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("rows left: %d %v", n, err)
			}
		})
	}
}
