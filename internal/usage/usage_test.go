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
