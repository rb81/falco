// These tests check that usage is recorded, summed per model and removed.
package usage

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestLedger(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ctx := context.Background()
	s, err := New(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, db); err != nil {
		t.Fatalf("second New must be harmless: %v", err)
	}
	_ = s.Record(ctx, "c1", "", "m-a", 100, 10)
	_ = s.Record(ctx, "c1", "", "m-a", 300, 20)
	_ = s.Record(ctx, "c1", "", "m-b", 50, 5)
	_ = s.Record(ctx, "c2", "", "m-a", 999, 99)
	sum, err := s.Conversation(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Models) != 2 || sum.Models[0].Input != 400 || sum.Models[0].Output != 30 || sum.Models[0].Calls != 2 {
		t.Fatalf("totals = %+v", sum.Models)
	}
	if sum.LastModel != "m-b" || sum.LastInput != 50 {
		t.Fatalf("last = %q %d", sum.LastModel, sum.LastInput)
	}
	// Worker calls count toward the conversation total but not its context.
	_ = s.Record(ctx, "c1", "w1", "m-w", 7000, 70)
	agg, _ := s.Conversation(ctx, "c1")
	if len(agg.Models) != 3 || agg.LastModel != "m-b" || agg.LastInput != 50 {
		t.Fatalf("with worker = %+v", agg)
	}
	if w, _ := s.Worker(ctx, "w1"); len(w.Models) != 1 || w.LastInput != 7000 {
		t.Fatalf("worker = %+v", w)
	}
	if err := s.Delete(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	if sum, _ := s.Conversation(ctx, "c1"); len(sum.Models) != 0 || sum.LastInput != 0 {
		t.Fatalf("after delete = %+v", sum)
	}
}

// TestOverview checks that the overview separates the agent from workers and
// counts tool calls for both, listing only workers that used something.
func TestOverview(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ctx := context.Background()
	s, err := New(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE conversation_turns (id INTEGER PRIMARY KEY, kind TEXT)`,
		`CREATE TABLE workers (queue_order INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT, goal TEXT, status TEXT)`,
		`CREATE TABLE worker_call_logs (id INTEGER PRIMARY KEY, worker_id TEXT, kind TEXT)`,
		`INSERT INTO conversation_turns(kind) VALUES ('call'), ('tool'), ('call'), ('user')`,
		`INSERT INTO workers(id, goal, status) VALUES ('w1', 'one', 'completed'), ('w2', 'two', 'running'), ('w3', 'idle', 'queued')`,
		`INSERT INTO worker_call_logs(worker_id, kind) VALUES ('w1', 'tool_call'), ('w1', 'tool_result'), ('w2', 'tool_call'), ('w2', 'tool_call')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Record(ctx, "c1", "", "m-a", 100, 10)
	_ = s.Record(ctx, "c1", "w1", "m-b", 50, 5)
	o, err := s.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Agent.Models) != 1 || o.Agent.ToolCalls != 2 {
		t.Fatalf("agent = %+v", o.Agent)
	}
	if o.WorkersTotal != 2 || len(o.Workers) != 2 || o.Workers[0].ID != "w2" || o.Workers[0].ToolCalls != 2 || len(o.Workers[0].Models) != 0 {
		t.Fatalf("workers = %+v", o.Workers)
	}
	if w := o.Workers[1]; w.ID != "w1" || w.ToolCalls != 1 || len(w.Models) != 1 || w.Models[0].Input != 50 || w.Goal != "one" {
		t.Fatalf("w1 = %+v", w)
	}
}
