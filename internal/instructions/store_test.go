// Tests editable instruction storage, validation, concurrency and durability.
package instructions

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"falco/internal/nowctx"
	"falco/internal/storage"
)

// TestStorePersistsSeparateFields checks edits survive reopening and do not cross fields.
func TestStorePersistsSeparateFields(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "instructions.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	store := New(db)
	if settings, err := store.Get(ctx); err != nil || settings != (Settings{}) {
		t.Fatalf("initial settings: %#v, %v", settings, err)
	}
	if err := store.SetPersonality(ctx, "Patient and concise."); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGeneralInstructions(ctx, "Explain uncertainty."); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settings, err := New(db).Get(ctx)
	if err != nil || settings.Personality != "Patient and concise." ||
		settings.GeneralInstructions != "Explain uncertainty." {
		t.Fatalf("reopened settings: %#v, %v", settings, err)
	}
	store = New(db)
	if err := store.SetPersonality(ctx, ""); err != nil {
		t.Fatal(err)
	}
	settings, err = store.Get(ctx)
	if err != nil || settings.Personality != "" ||
		settings.GeneralInstructions != "Explain uncertainty." {
		t.Fatalf("cleared personality: %#v, %v", settings, err)
	}
}

// TestStoreValidationRejectsInvalidText rejects bad input and allows the exact limit.
func TestStoreValidationRejectsInvalidText(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := New(db)
	if err := store.SetPersonality(ctx, "retained"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Repeat("x", MaxPersonalityBytes+1),
		"bad\x00text",
		string([]byte{0xff}),
	} {
		if err := store.SetPersonality(ctx, invalid); !errors.Is(err, ErrInvalid) {
			t.Errorf("SetPersonality(%q) error = %v, want ErrInvalid", invalid, err)
		}
	}
	if err := store.SetPersonality(ctx, strings.Repeat("x", MaxPersonalityBytes)); err != nil {
		t.Fatalf("maximum-sized personality rejected: %v", err)
	}
	if _, err := db.Exec(`UPDATE agent_instructions SET personality = ? WHERE id = 1`,
		strings.Repeat("x", MaxPersonalityBytes+1)); err == nil {
		t.Fatal("database accepted oversized personality text")
	}
	settings, err := store.Get(ctx)
	if err != nil || len(settings.Personality) != MaxPersonalityBytes {
		t.Fatalf("saved boundary value: %d bytes, %v", len(settings.Personality), err)
	}
	if err := store.SetGeneralInstructions(ctx, strings.Repeat("y", MaxGeneralInstructionsBytes+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized general instructions error = %v, want ErrInvalid", err)
	}
	if err := store.SetGeneralInstructions(ctx, strings.Repeat("y", MaxGeneralInstructionsBytes)); err != nil {
		t.Fatalf("maximum-sized general instructions rejected: %v", err)
	}
	if _, err := db.Exec(`UPDATE agent_instructions SET general_instructions = ? WHERE id = 1`,
		strings.Repeat("y", MaxGeneralInstructionsBytes+1)); err == nil {
		t.Fatal("database accepted oversized general instructions")
	}
}

// TestConcurrentIndependentEdits preserves both fields when edits overlap.
func TestConcurrentIndependentEdits(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := New(db)
	const writes = 50
	var wg sync.WaitGroup
	errs := make(chan error, writes*2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range writes {
			if err := store.SetPersonality(ctx, "personality "+string(rune('A'+i%26))); err != nil {
				errs <- err
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range writes {
			if err := store.SetGeneralInstructions(ctx, "general "+string(rune('A'+i%26))); err != nil {
				errs <- err
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	settings, err := store.Get(ctx)
	if err != nil || !strings.HasPrefix(settings.Personality, "personality ") ||
		!strings.HasPrefix(settings.GeneralInstructions, "general ") {
		t.Fatalf("concurrent settings: %#v, %v", settings, err)
	}
}

// TestProfileRoundTripAndLimits checks the agent name and description are saved
// together and that over-long or invalid text is refused.
func TestProfileRoundTripAndLimits(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := New(db)
	if p, err := store.GetProfile(ctx); err != nil || p != (Profile{}) {
		t.Fatalf("initial profile: %#v, %v", p, err)
	}
	want := Profile{Name: "Ada", Description: "Research helper"}
	if err := store.SetProfile(ctx, want); err != nil {
		t.Fatal(err)
	}
	if p, err := store.GetProfile(ctx); err != nil || p != want {
		t.Fatalf("saved profile: %#v, %v", p, err)
	}
	for _, bad := range []Profile{{Name: strings.Repeat("x", MaxNameBytes+1)}, {Description: strings.Repeat("x", MaxDescriptionBytes+1)}, {Name: "a\x00b"}} {
		if err := store.SetProfile(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %#v: %v", bad, err)
		}
	}
}

// TestUserContextRoundTrip checks the timezone and location are saved, and
// that bad zones or multi-line locations are refused.
func TestUserContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := New(db)
	if c, err := store.GetContext(ctx); err != nil || c != (nowctx.Settings{}) {
		t.Fatalf("initial: %#v %v", c, err)
	}
	want := nowctx.Settings{Timezone: "Europe/London", Location: "Leeds, UK"}
	if err := store.SetContext(ctx, want); err != nil {
		t.Fatal(err)
	}
	if c, err := store.GetContext(ctx); err != nil || c != want {
		t.Fatalf("got %#v %v", c, err)
	}
	for _, bad := range []nowctx.Settings{{Timezone: "Mars/Base"}, {Location: "a\nb"}} {
		if err := store.SetContext(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%#v accepted: %v", bad, err)
		}
	}
}

// TestSaveAllIsAtomic checks that SaveAll saves the four values together and
// that a rejected save changes nothing, not even the fields that were valid.
func TestSaveAllIsAtomic(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "all.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := New(db)

	seedSettings := Settings{Personality: "Calm.", GeneralInstructions: "Be brief."}
	seedProfile := Profile{Name: "Ada", Description: "Helper"}
	seedContext := nowctx.Settings{Timezone: "Europe/London", Location: "Leeds, UK"}
	if err := store.SaveAll(ctx, seedSettings, seedProfile, seedContext); err != nil {
		t.Fatal(err)
	}
	// A valid save replaces all four values.
	wantSettings := Settings{Personality: "Curious.", GeneralInstructions: "Show work."}
	wantProfile := Profile{Name: "Grace", Description: "Reviewer"}
	wantContext := nowctx.Settings{Timezone: "Europe/Berlin", Location: "Berlin, DE"}
	if err := store.SaveAll(ctx, wantSettings, wantProfile, wantContext); err != nil {
		t.Fatal(err)
	}
	if st, _ := store.Get(ctx); st != wantSettings {
		t.Fatalf("settings: %#v", st)
	}
	if p, _ := store.GetProfile(ctx); p != wantProfile {
		t.Fatalf("profile: %#v", p)
	}
	if c, _ := store.GetContext(ctx); c != wantContext {
		t.Fatalf("context: %#v", c)
	}

	// Each bad value is refused and leaves every field at its saved value.
	bad := []struct {
		name     string
		settings Settings
		profile  Profile
		context  nowctx.Settings
	}{
		{"personality", Settings{Personality: "a\x00b", GeneralInstructions: "Show work."}, wantProfile, wantContext},
		{"general", Settings{Personality: "Curious.", GeneralInstructions: strings.Repeat("x", MaxGeneralInstructionsBytes+1)}, wantProfile, wantContext},
		{"profile", wantSettings, Profile{Name: strings.Repeat("x", MaxNameBytes+1)}, wantContext},
		{"context", wantSettings, wantProfile, nowctx.Settings{Timezone: "Mars/Base"}},
	}
	for _, b := range bad {
		if err := store.SaveAll(ctx, b.settings, b.profile, b.context); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: accepted: %v", b.name, err)
		}
		if st, _ := store.Get(ctx); st != wantSettings {
			t.Errorf("%s: settings changed to %#v", b.name, st)
		}
		if p, _ := store.GetProfile(ctx); p != wantProfile {
			t.Errorf("%s: profile changed to %#v", b.name, p)
		}
		if c, _ := store.GetContext(ctx); c != wantContext {
			t.Errorf("%s: context changed to %#v", b.name, c)
		}
	}
}

// TestSaveAllRollsBackMidTransaction forces a write failure on the LAST table
// inside SaveAll (a SQLite trigger that aborts user_context writes) and checks
// that the earlier writes of the same call are rolled back, not persisted.
// An implementation that only validated first but wrote without a transaction
// would leave the new personality, general text and profile behind.
func TestSaveAllRollsBackMidTransaction(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "tx.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := New(db)

	seedSettings := Settings{Personality: "Calm.", GeneralInstructions: "Be brief."}
	seedProfile := Profile{Name: "Ada", Description: "Helper"}
	seedContext := nowctx.Settings{Timezone: "Europe/London", Location: "Leeds, UK"}
	if err := store.SaveAll(ctx, seedSettings, seedProfile, seedContext); err != nil {
		t.Fatal(err)
	}

	// Any write to user_context fails, no matter whether the upsert takes the
	// insert or the update path.
	for _, q := range []string{
		`CREATE TRIGGER fail_context_ins BEFORE INSERT ON user_context BEGIN SELECT RAISE(ABORT, 'forced context failure'); END`,
		`CREATE TRIGGER fail_context_upd BEFORE UPDATE ON user_context BEGIN SELECT RAISE(ABORT, 'forced context failure'); END`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	newSettings := Settings{Personality: "Curious.", GeneralInstructions: "Show work."}
	newProfile := Profile{Name: "Grace", Description: "Reviewer"}
	newContext := nowctx.Settings{Timezone: "Europe/Berlin", Location: "Berlin, DE"}
	err = store.SaveAll(ctx, newSettings, newProfile, newContext)
	if err == nil {
		t.Fatal("SaveAll succeeded despite the aborting trigger")
	}
	if errors.Is(err, ErrInvalid) {
		t.Fatalf("write failure reported as invalid input: %v", err)
	}
	// Nothing from the failed call may survive: the three earlier writes must
	// have been rolled back with the transaction.
	if st, _ := store.Get(ctx); st != seedSettings {
		t.Fatalf("settings survived a failed save: %#v", st)
	}
	if p, _ := store.GetProfile(ctx); p != seedProfile {
		t.Fatalf("profile survived a failed save: %#v", p)
	}
	if c, _ := store.GetContext(ctx); c != seedContext {
		t.Fatalf("context survived a failed save: %#v", c)
	}

	// Without the trigger the same call succeeds, so the trigger was the only
	// obstacle.
	for _, q := range []string{
		`DROP TRIGGER fail_context_ins`,
		`DROP TRIGGER fail_context_upd`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveAll(ctx, newSettings, newProfile, newContext); err != nil {
		t.Fatalf("save after dropping the trigger: %v", err)
	}
	if st, _ := store.Get(ctx); st != newSettings {
		t.Fatalf("settings after unblocked save: %#v", st)
	}
}
