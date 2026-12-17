// Tests for the ctx.records helpers: calls reach the bound store, store errors
// reach the plugin as catchable errors, and a plugin without a store is denied.
package pluginrt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// fakeRecords keeps records in memory and rejects the collection "bad".
type fakeRecords struct{ m map[string]map[string]any }

func (f *fakeRecords) Put(_ context.Context, c, id string, fields map[string]any) error {
	if c == "bad" {
		return errors.New("records: undeclared collection")
	}
	f.m[c+"/"+id] = fields
	return nil
}
func (f *fakeRecords) Get(_ context.Context, c, id string) (map[string]any, bool, error) {
	v, ok := f.m[c+"/"+id]
	return v, ok, nil
}
func (f *fakeRecords) Delete(_ context.Context, c, id string) (bool, error) {
	_, ok := f.m[c+"/"+id]
	delete(f.m, c+"/"+id)
	return ok, nil
}
func (f *fakeRecords) List(_ context.Context, c, after string, limit int) ([]RecordEntry, error) {
	return []RecordEntry{{ID: "n1", Fields: f.m[c+"/n1"]}}, nil
}

// recordsPlugin exercises every helper and reports what the plugin saw.
const recordsPlugin = `/*
---
id: rec-plugin
name: Rec
version: 1.0.0
adapter: channel
purpose: Exercise records.
permissions:
  helpers: [log]
---
*/
export default {
  async run(req, ctx) {
    let err = "";
    try { ctx.records.put("bad", "x", { a: 1 }); } catch (e) { err = String(e.message || e); }
    ctx.records.put("notes", "n1", { body: "hi", n: 2 });
    return {
      err,
      got: ctx.records.get("notes", "n1"),
      missing: ctx.records.get("notes", "zz"),
      list: ctx.records.list("notes", { limit: 5 }),
      deleted: ctx.records.delete("notes", "n1"),
      after: ctx.records.get("notes", "n1"),
    };
  }
};`

func TestRecordsHelpers(t *testing.T) {
	eng := newTestEngine(t)
	call := Call{PluginID: "rec-plugin", InstanceID: "i", Code: recordsPlugin, Operation: "run",
		Permissions: Permissions{Helpers: []string{"log"}}}

	call.Records = &fakeRecords{m: map[string]map[string]any{}}
	resp, err := eng.Call(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Err     string         `json:"err"`
		Got     map[string]any `json:"got"`
		Missing any            `json:"missing"`
		List    []RecordEntry  `json:"list"`
		Deleted bool           `json:"deleted"`
		After   any            `json:"after"`
	}
	if err := json.Unmarshal(resp.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Err == "" || out.Got["body"] != "hi" || out.Missing != nil || len(out.List) != 1 || !out.Deleted || out.After != nil {
		t.Fatalf("unexpected output: %s", resp.Output)
	}

	// Without a store the helper is denied and the plugin's call fails.
	call.Records = nil
	if _, err := eng.Call(context.Background(), call); err == nil {
		t.Fatal("expected the denial to fail the call")
	}
}
