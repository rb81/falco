// This file tests safe reporting of real SQLite failures without inventing committed state.
package runner

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"falco/internal/results"
	"falco/internal/storage"
	"falco/internal/workers"
)

const storageDiagnostic = "synthetic-storage-credential"

// TestProtectedGuidancePersistenceFailure leaves failed delivery pending and reports a store failure.
func TestProtectedGuidancePersistenceFailure(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
	worker := createWorker(t, ws, 3, 10)
	if _, err := ws.AddGuidance(ctx, worker.ID, "safe guidance"); err != nil {
		t.Fatal(err)
	}
	db := runnerDatabase(t, ws)
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_delivery BEFORE UPDATE OF delivered ON inbox_messages
		BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`); err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "safe", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, storageDiagnostic)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.RunNext(ctx)
	assertPersistenceError(t, err, true)
	got, err := ws.Get(ctx, worker.ID)
	if err != nil || got.Status != workers.Failed {
		t.Fatalf("failed delivery reported success: %#v, %v", got, err)
	}
	pending, err := ws.PendingGuidanceAfter(ctx, worker.ID, 0, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("failed delivery was acknowledged: %#v, %v", pending, err)
	}
}

// runnerDatabase opens the shared file for controlled SQLite failure injection.
func runnerDatabase(t *testing.T, ws *workers.Store) *sql.DB {
	t.Helper()
	path, err := ws.DatabasePath(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// assertPersistenceError checks both visible diagnostics and the retained error chain.
func assertPersistenceError(t *testing.T, err error, protected bool) {
	t.Helper()
	if err == nil {
		t.Fatal("storage failure reported success")
	}
	var sqliteError interface{ Code() int }
	if protected {
		if !errors.Is(err, ErrPersistence) || strings.Contains(err.Error(), storageDiagnostic) ||
			errors.As(err, &sqliteError) {
			t.Fatalf("unsafe persistence reporting: %v", err)
		}
	} else if !strings.Contains(err.Error(), storageDiagnostic) || !errors.As(err, &sqliteError) ||
		errors.Is(err, ErrPersistence) {
		t.Fatalf("default storage diagnostics changed: %v", err)
	}
}

// TestPersistenceFailures covers claims, result writes, terminal writes and failed fallbacks.
func TestPersistenceFailures(t *testing.T) {
	tests := []struct {
		name      string
		trigger   string
		status    workers.Status
		results   int
		tool      bool
		redaction bool
	}{
		{"claim", `CREATE TRIGGER fail_claim BEFORE UPDATE OF status ON workers
			WHEN NEW.status = 'running'
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Queued, 0, false, false},
		{"final result", `CREATE TRIGGER fail_result BEFORE INSERT ON results
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Failed, 0, false, false},
		{"terminal state", `CREATE TRIGGER fail_finish BEFORE UPDATE OF status ON workers
			WHEN NEW.status <> 'running'
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Running, 1, false, false},
		{"handoff", `CREATE TRIGGER fail_handoff BEFORE INSERT ON worker_handoffs
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Running, 1, false, false},
		{"tool result", `CREATE TRIGGER fail_tool BEFORE INSERT ON results WHEN NEW.tool <> ''
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Failed, 1, true, false},
		{"result and fallback", `CREATE TRIGGER fail_result BEFORE INSERT ON results
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;
			CREATE TRIGGER fail_fallback BEFORE UPDATE OF status ON workers WHEN NEW.status = 'failed'
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Running, 0, false, false},
		{"redaction and fallback", `CREATE TRIGGER fail_finish BEFORE UPDATE OF status ON workers
			WHEN NEW.status <> 'running'
			BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`, workers.Running, 0, false, true},
	}
	for _, tt := range tests {
		for _, protected := range []bool{false, true} {
			t.Run(tt.name+"/"+map[bool]string{false: "default", true: "protected"}[protected], func(t *testing.T) {
				ctx := context.Background()
				ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
				worker := originWorker(t, ws)
				db := runnerDatabase(t, ws)
				if _, err := db.ExecContext(ctx, tt.trigger); err != nil {
					t.Fatal(err)
				}
				model := modelFunc(func(context.Context, Request) (Turn, error) {
					if tt.tool {
						return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
					}
					output := "safe"
					if tt.redaction {
						output = "RED"
					}
					return Turn{Complete: &Completion{Output: output, Summary: "done"}}, nil
				})
				tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "safe", nil })
				var options []Option
				if protected {
					options = []Option{WithRedactor(knownRedactor(t, storageDiagnostic, "RED"))}
				}
				r, err := New(ctx, ws, rs, model, tools, 1, 3, options...)
				if err != nil {
					t.Fatal(err)
				}
				id, err := r.RunNext(ctx)
				assertPersistenceError(t, err, protected)
				if tt.status == workers.Queued {
					if id != "" {
						t.Fatal("failed claim returned a claimed ID")
					}
				} else if id != worker.ID {
					t.Fatal("lost claimed worker ID")
				}
				if protected && tt.redaction && !errors.Is(err, ErrRedaction) {
					t.Fatal("persistence error hid redaction failure")
				}
				got, getErr := ws.Get(ctx, worker.ID)
				if getErr != nil || got.Status != tt.status || (got.ResultID != "") != tt.tool {
					t.Fatalf("incorrect committed state: %#v, %v", got, getErr)
				}
				wantResults := tt.results
				if tt.redaction && !protected {
					wantResults = 1
				}
				if _, count := persistedText(t, rs); count != wantResults {
					t.Fatalf("committed results: %d, want %d", count, wantResults)
				}
				var handoffs int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM worker_handoffs").Scan(&handoffs); err != nil {
					t.Fatal(err)
				}
				if tt.status != workers.Failed && handoffs != 0 {
					t.Fatal("uncommitted terminal state left a handoff")
				}
			})
		}
	}
}

// TestCancelledInspectionFailure protects read diagnostics without claiming cancellation was persisted.
func TestCancelledInspectionFailure(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "protected"}[protected], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
			worker := createWorker(t, ws, 3, 10)
			db := runnerDatabase(t, ws)
			model := modelFunc(func(context.Context, Request) (Turn, error) {
				// A broken view makes the post-cancellation read report a sensitive table name.
				if _, err := db.ExecContext(context.Background(), `ALTER TABLE workers RENAME TO saved_workers;
					CREATE VIEW workers AS SELECT * FROM "synthetic-storage-credential";`); err != nil {
					t.Fatal(err)
				}
				cancel()
				return Turn{Partial: "safe"}, context.Canceled
			})
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
			var options []Option
			if protected {
				options = []Option{WithRedactor(knownRedactor(t, storageDiagnostic))}
			}
			r, err := New(context.Background(), ws, rs, model, tools, 1, 3, options...)
			if err != nil {
				t.Fatal(err)
			}
			id, err := r.RunNext(ctx)
			assertPersistenceError(t, err, protected)
			if id != worker.ID || errors.Is(err, context.Canceled) != protected {
				t.Fatalf("incorrect cancellation reporting: %v", err)
			}
			if _, err := db.ExecContext(context.Background(), `DROP VIEW workers;
				ALTER TABLE saved_workers RENAME TO workers;`); err != nil {
				t.Fatal(err)
			}
			got, err := ws.Get(context.Background(), worker.ID)
			if err != nil || got.Status != workers.Running || got.ResultID != "" {
				t.Fatalf("inspection failure invented terminal state: %#v, %v", got, err)
			}
			var count int
			if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM results").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatal("failed inspection persisted an output")
			}
		})
	}
}

// TestStoppedPersistenceFailure checks both failed rewrite writes and failed stopped-state commits.
func TestStoppedPersistenceFailure(t *testing.T) {
	for _, failResult := range []bool{false, true} {
		for _, protected := range []bool{false, true} {
			t.Run(map[bool]string{false: "state", true: "rewrite"}[failResult]+"/"+
				map[bool]string{false: "default", true: "protected"}[protected], func(t *testing.T) {
				ctx := context.Background()
				ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
				worker := originWorker(t, ws)
				if _, err := ws.ClaimNext(ctx); err != nil {
					t.Fatal(err)
				}
				if err := ws.RequestStop(ctx, worker.ID); err != nil {
					t.Fatal(err)
				}
				db := runnerDatabase(t, ws)
				trigger := `CREATE TRIGGER fail_stop BEFORE UPDATE OF status ON workers WHEN NEW.status = 'stopped'
					BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`
				wantStatus, wantResults := workers.Running, 2
				if failResult {
					trigger = `CREATE TRIGGER fail_rewrite BEFORE INSERT ON results WHEN NEW.incomplete = 1
						BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`
					wantStatus, wantResults = workers.Failed, 1
				}
				if _, err := db.ExecContext(ctx, trigger); err != nil {
					t.Fatal(err)
				}
				model := modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil })
				tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
				var options []Option
				if protected {
					options = []Option{WithRedactor(knownRedactor(t, storageDiagnostic))}
				}
				r, err := New(ctx, ws, rs, model, tools, 1, 3, options...)
				if err != nil {
					t.Fatal(err)
				}
				err = r.finish(ctx, worker.ID, outcome{status: workers.Completed, output: "safe", summary: "done"})
				assertPersistenceError(t, err, protected)
				if errors.Is(err, ErrStopped) {
					t.Fatal("failed stopped-state persistence reported a committed stop")
				}
				got, err := ws.Get(ctx, worker.ID)
				if err != nil || got.Status != wantStatus || got.ResultID != "" {
					t.Fatalf("incorrect committed stop state: %#v, %v", got, err)
				}
				if _, count := persistedText(t, rs); count != wantResults {
					t.Fatal("incorrect rewrite result count")
				}
			})
		}
	}
}

// TestStopRequestPersistenceFailure leaves both durable stop state and active cancellation untouched.
func TestStopRequestPersistenceFailure(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
	worker := createWorker(t, ws, 3, 10)
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	db := runnerDatabase(t, ws)
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_stop_request BEFORE UPDATE OF stop_requested ON workers
		BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`); err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil })
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, storageDiagnostic)))
	if err != nil {
		t.Fatal(err)
	}
	cancelled := false
	r.active[worker.ID] = func() { cancelled = true }
	assertPersistenceError(t, r.Stop(ctx, worker.ID), true)
	got, err := ws.Get(ctx, worker.ID)
	if err != nil || cancelled || got.StopRequested || got.Status != workers.Running {
		t.Fatalf("failed request changed stop state: %#v, %v", got, err)
	}
}

// TestProtectedOutcomeAndPersistenceFailure retains execution categories without committing them.
func TestProtectedOutcomeAndPersistenceFailure(t *testing.T) {
	for _, mode := range []string{"limit", "cancel", "stop"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
			worker := createWorker(t, ws, 3, 10)
			db := runnerDatabase(t, ws)
			if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_final BEFORE INSERT ON results WHEN NEW.tool = ''
					BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;
					CREATE TRIGGER fail_fallback BEFORE UPDATE OF status ON workers WHEN NEW.status = 'failed'
					BEGIN SELECT RAISE(ABORT, 'synthetic-storage-credential'); END;`); err != nil {
				t.Fatal(err)
			}
			var r *Runner
			model := modelFunc(func(context.Context, Request) (Turn, error) {
				if mode == "limit" {
					return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
				}
				if mode == "stop" {
					if err := r.Stop(ctx, worker.ID); err != nil {
						t.Fatal(err)
					}
				} else {
					cancel()
				}
				return Turn{Partial: "safe"}, context.Canceled
			})
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "safe", nil })
			var err error
			r, err = New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, storageDiagnostic)))
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.RunNext(ctx)
			assertPersistenceError(t, err, true)
			wantCategory := map[string]error{"limit": ErrLimited, "cancel": context.Canceled, "stop": ErrStopped}[mode]
			if !errors.Is(err, wantCategory) {
				t.Fatalf("persistence failure lost outcome category: %v", err)
			}
			got, err := ws.Get(context.Background(), worker.ID)
			if err != nil || got.Status != workers.Running || got.ResultID != "" {
				t.Fatalf("reported uncommitted outcome: %#v, %v", got, err)
			}
		})
	}
}

// TestProtectedQueueAndConflictCategories distinguishes no work from a failed state transition.
func TestProtectedQueueAndConflictCategories(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "safe", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, storageDiagnostic)))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := r.RunNext(ctx); id != "" || err != workers.ErrQueueEmpty {
		t.Fatalf("empty queue misreported: %q, %v", id, err)
	}
	worker := createWorker(t, ws, 3, 10)
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	err = r.finish(ctx, worker.ID, outcome{status: workers.Completed, output: "safe", summary: "changed"})
	if !errors.Is(err, ErrPersistence) || !errors.Is(err, workers.ErrConflict) {
		t.Fatalf("conflict category lost: %v", err)
	}
	got, err := ws.Get(ctx, worker.ID)
	if err != nil || got.Status != workers.Completed || got.Summary != "done" {
		t.Fatalf("failed transition changed committed state: %#v, %v", got, err)
	}
}
