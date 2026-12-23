// Tests for the settings API: the instruction texts are saved all at once, so
// a rejected request changes nothing.
package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/instructions"
	"falco/internal/nowctx"
	"falco/internal/storage"
)

// instructionsServer builds a Server with only the instructions store wired.
func instructionsServer(t *testing.T) (*Server, *instructions.Store, *sql.DB) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := instructions.New(db)
	return &Server{d: Deps{Instructions: store}}, store, db
}

// putInstructionsCall sends one PUT /api/instructions body and returns the code.
func putInstructionsCall(s *Server, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPut, "/api/instructions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.putInstructions(w, r)
	return w
}

// TestPutInstructionsIsAtomic checks the settings save: a valid request saves
// all four values, and a request whose personality is refused changes nothing,
// not even the timezone, profile and general text that were valid.
func TestPutInstructionsIsAtomic(t *testing.T) {
	s, store, _ := instructionsServer(t)
	ctx := context.Background()
	seedSettings := instructions.Settings{Personality: "Calm.", GeneralInstructions: "Be brief."}
	seedProfile := instructions.Profile{Name: "Ada", Description: "Helper"}
	seedContext := nowctx.Settings{Timezone: "Europe/London", Location: "Leeds, UK"}
	if err := store.SaveAll(ctx, seedSettings, seedProfile, seedContext); err != nil {
		t.Fatal(err)
	}

	// A valid request saves everything and answers with the saved values.
	w := putInstructionsCall(s, `{"personality":"Curious.","general_instructions":"Show work.","agent_name":"Grace","agent_description":"Reviewer","timezone":"Europe/Berlin","location":"Berlin, DE"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("valid save: %d %s", w.Code, w.Body)
	}
	if st, _ := store.Get(ctx); st != (instructions.Settings{Personality: "Curious.", GeneralInstructions: "Show work."}) {
		t.Fatalf("settings after save: %#v", st)
	}

	// A NUL byte in the personality is refused, and the previously valid
	// fields of the same request must not have been saved either. Before the
	// save became one transaction, this request persisted the timezone,
	// profile and general text and only then failed.
	w = putInstructionsCall(s, `{"personality":"Bad\u0000text","general_instructions":"Changed.","agent_name":"Changed","agent_description":"Changed","timezone":"Europe/Paris","location":"Paris, FR"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "personality is not valid text") {
		t.Fatalf("refused save: %d %s", w.Code, w.Body)
	}
	if st, _ := store.Get(ctx); st != (instructions.Settings{Personality: "Curious.", GeneralInstructions: "Show work."}) {
		t.Fatalf("settings changed by a refused request: %#v", st)
	}
	if p, _ := store.GetProfile(ctx); p != (instructions.Profile{Name: "Grace", Description: "Reviewer"}) {
		t.Fatalf("profile changed by a refused request: %#v", p)
	}
	if c, _ := store.GetContext(ctx); c != (nowctx.Settings{Timezone: "Europe/Berlin", Location: "Berlin, DE"}) {
		t.Fatalf("context changed by a refused request: %#v", c)
	}

	// The same holds when the general instructions are the refused field.
	w = putInstructionsCall(s, `{"personality":"Changed.","general_instructions":"Bad\u0000text","agent_name":"Changed","agent_description":"Changed","timezone":"Europe/Paris","location":"Paris, FR"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "general instructions are not valid text") {
		t.Fatalf("refused general save: %d %s", w.Code, w.Body)
	}
	if st, _ := store.Get(ctx); st != (instructions.Settings{Personality: "Curious.", GeneralInstructions: "Show work."}) {
		t.Fatalf("settings changed by a refused request: %#v", st)
	}
	if p, _ := store.GetProfile(ctx); p != (instructions.Profile{Name: "Grace", Description: "Reviewer"}) {
		t.Fatalf("profile changed by a refused request: %#v", p)
	}
	if c, _ := store.GetContext(ctx); c != (nowctx.Settings{Timezone: "Europe/Berlin", Location: "Berlin, DE"}) {
		t.Fatalf("context changed by a refused request: %#v", c)
	}

	// The refusal answers with the saved values, not the rejected ones.
	var got instructionsJSON
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/instructions", nil)
	rec := httptest.NewRecorder()
	s.getInstructions(rec, r)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Personality != "Curious." || got.Name != "Grace" || got.Timezone != "Europe/Berlin" {
		t.Fatalf("get after refusal: %s", rec.Body)
	}
}

// TestPutInstructionsWriteFailureRollsBack forces the last write of the save
// to fail inside the transaction (a SQLite trigger that aborts user_context
// writes) and checks the handler answers 500 and persists nothing, including
// the fields written earlier in the same call.
func TestPutInstructionsWriteFailureRollsBack(t *testing.T) {
	s, store, db := instructionsServer(t)
	ctx := context.Background()
	seedSettings := instructions.Settings{Personality: "Calm.", GeneralInstructions: "Be brief."}
	seedProfile := instructions.Profile{Name: "Ada", Description: "Helper"}
	seedContext := nowctx.Settings{Timezone: "Europe/London", Location: "Leeds, UK"}
	if err := store.SaveAll(ctx, seedSettings, seedProfile, seedContext); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TRIGGER fail_context_ins BEFORE INSERT ON user_context BEGIN SELECT RAISE(ABORT, 'forced context failure'); END`,
		`CREATE TRIGGER fail_context_upd BEFORE UPDATE ON user_context BEGIN SELECT RAISE(ABORT, 'forced context failure'); END`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	// A fully valid request whose last write fails is a server fault, not a
	// validation refusal, and it changes nothing.
	w := putInstructionsCall(s, `{"personality":"Curious.","general_instructions":"Show work.","agent_name":"Grace","agent_description":"Reviewer","timezone":"Europe/Berlin","location":"Berlin, DE"}`)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "could not save instructions") {
		t.Fatalf("write failure reply: %d %s", w.Code, w.Body)
	}
	if st, _ := store.Get(ctx); st != seedSettings {
		t.Fatalf("settings survived a failed save: %#v", st)
	}
	if p, _ := store.GetProfile(ctx); p != seedProfile {
		t.Fatalf("profile survived a failed save: %#v", p)
	}
	if c, _ := store.GetContext(ctx); c != seedContext {
		t.Fatalf("context survived a failed save: %#v", c)
	}
}
