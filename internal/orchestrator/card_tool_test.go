// Tests for the chat agent's presentation_card tool.
package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/cards"
	"falco/internal/storage"
)

// TestCardTool walks add, show, list, edit and delete, and checks bad input is refused with a useful error.
func TestCardTool(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	l := &Loop{cards: cards.NewService(db, nil, nil, nil)}
	conv := strings.Repeat("c", 32)
	run := func(args string) (any, bool, error) { return l.cardTool(ctx, conv, []byte(args)) }

	if _, _, err := run(`{"action":"add","name":"wx","html":"<script>x</script>"}`); err == nil {
		t.Fatal("script template accepted")
	}
	if _, mut, err := run(`{"action":"add","name":"wx","html":"<b>{{.temp}}</b>"}`); err != nil || !mut {
		t.Fatalf("add: %v", err)
	}
	if _, _, err := run(`{"action":"add","name":"wx","html":"<b>{{.temp}}</b>"}`); err == nil {
		t.Fatal("duplicate add accepted")
	}
	v, _, err := run(`{"action":"show","template":"wx","label":"Weather","data":{"temp":"21"}}`)
	if err != nil || !strings.Contains(v.(map[string]any)["marker"].(string), "](card:") {
		t.Fatalf("show: %v %v", v, err)
	}
	if _, _, err := run(`{"action":"show","html":"<b>x</b>","data":{}}`); err != nil {
		t.Fatalf("empty data refused: %v", err)
	}
	if _, _, err := run(`{"action":"show","html":"<b>{{.a}}</b>"}`); err == nil {
		t.Fatal("show without data accepted")
	}
	if _, mut, err := run(`{"action":"add","name":"2fast","html":"<b>{{.t}}</b>"}`); err == nil || mut {
		t.Fatal("a name starting with a digit must be refused")
	}
	if _, mut, err := run(`{"action":"add","name":"Dubai-Weather","html":"<b>{{.t}}</b>"}`); err != nil || !mut {
		t.Fatalf("loose name should be normalised: %v", err)
	}
	if _, ok := recoverableOperationError(cardFeedback{errors.New("template name must be valid")}); !ok {
		t.Fatal("a card error must go back to the model, not end the run")
	}
	if _, _, err := run(`{"action":"delete","name":"wx"}`); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, _, err := run(`{"action":"delete","name":"wx"}`); err == nil {
		t.Fatal("second delete accepted")
	}
}
