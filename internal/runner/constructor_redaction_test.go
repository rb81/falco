// This file tests diagnostic protection before a runner is successfully constructed.
package runner

import (
	"context"
	"errors"
	"testing"

	"falco/internal/toolpolicy"
)

// TestConstructorPersistenceFailures injects sensitive SQLite identity diagnostics in each component.
func TestConstructorPersistenceFailures(t *testing.T) {
	for _, constructor := range []string{"plain", "skills"} {
		for _, component := range []string{"worker", "result", "skill", "dispatcher"} {
			if constructor == "plain" && (component == "skill" || component == "dispatcher") {
				continue
			}
			for _, protected := range []bool{false, true} {
				t.Run(constructor+"/"+component+"/"+
					map[bool]string{false: "default", true: "protected"}[protected], func(t *testing.T) {
					ctx := context.Background()
					executor := skillExecutor(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
						t.Fatal("constructor dispatched a tool")
						return "", nil
					})
					ws, rs, ss, d, _ := skillFixture(t, executor)
					otherWS, otherRS, otherSS, otherD, _ := skillFixture(t, executor)
					broken := otherWS
					switch component {
					case "worker":
						broken = ws
					case "result":
						rs = otherRS
					case "skill":
						ss = otherSS
					case "dispatcher":
						d = otherD
					}
					db := runnerDatabase(t, broken)
					// A normal view shadows the identity pragma and exposes a synthetic table name.
					if _, err := db.ExecContext(ctx, `CREATE VIEW pragma_database_list AS
						SELECT * FROM "synthetic-storage-credential";`); err != nil {
						t.Fatal(err)
					}
					model := modelFunc(func(context.Context, Request) (Turn, error) {
						t.Fatal("constructor called the model")
						return Turn{}, nil
					})
					var options []Option
					if protected {
						options = []Option{WithRedactor(knownRedactor(t, storageDiagnostic))}
					}
					var r *Runner
					var err error
					if constructor == "plain" {
						r, err = New(ctx, ws, rs, model, d, 1, 3, options...)
					} else {
						r, err = NewWithSkills(ctx, ws, rs, model, d, ss, nil, 1, 3, options...)
					}
					assertPersistenceError(t, err, protected)
					if r != nil {
						t.Fatal("failed identity check returned a usable runner")
					}
				})
			}
		}
	}
}

// TestConstructorCancellationCategories retains cancellation without exposing store diagnostics.
func TestConstructorCancellationCategories(t *testing.T) {
	for _, constructor := range []string{"plain", "skills"} {
		for _, protected := range []bool{false, true} {
			t.Run(constructor+"/"+map[bool]string{false: "default", true: "protected"}[protected], func(t *testing.T) {
				ws, rs, ss, d, _ := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
					return "", nil
				})
				model := modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil })
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				var options []Option
				if protected {
					options = []Option{WithRedactor(knownRedactor(t, storageDiagnostic))}
				}
				var r *Runner
				var err error
				if constructor == "plain" {
					r, err = New(ctx, ws, rs, model, d, 1, 3, options...)
				} else {
					r, err = NewWithSkills(ctx, ws, rs, model, d, ss, nil, 1, 3, options...)
				}
				if r != nil || !errors.Is(err, context.Canceled) || errors.Is(err, ErrPersistence) != protected {
					t.Fatalf("incorrect constructor cancellation: %v", err)
				}
			})
		}
	}
}
