// These tests verify listing secret references and collecting decrypted values for redaction.
package secrets

import (
	"context"
	"runtime"
	"slices"
	"testing"
)

// TestListRefsAndAllValues checks metadata listing and fail-closed snapshot decryption.
func TestListRefsAndAllValues(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
	ctx := context.Background()
	dbPath, keyPath := fixture(t)
	db := database(t, dbPath)
	defer db.Close()

	store, err := Initialize(ctx, db, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "plugin:exa", "api_key", []byte("exa-secret")); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "plugin:openai", "api_key", []byte("openai-secret")); err != nil {
		t.Fatal(err)
	}

	refs, err := store.ListRefs(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0] != (Ref{"plugin:exa", "api_key"}) || refs[1] != (Ref{"plugin:openai", "api_key"}) {
		t.Fatalf("unexpected refs: %+v", refs)
	}
	scoped, err := store.ListRefs(ctx, "plugin:exa")
	if err != nil || len(scoped) != 1 || scoped[0] != (Ref{"plugin:exa", "api_key"}) {
		t.Fatalf("unexpected scoped refs: %+v (%v)", scoped, err)
	}

	vals, err := store.AllValues(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range vals {
		got = append(got, string(v))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"exa-secret", "openai-secret"}) {
		t.Fatalf("unexpected snapshot values: %v", got)
	}

	// Tampered ciphertext must fail closed in AllValues rather than skipping the entry.
	if _, err := db.Exec(`UPDATE secrets_values SET value = zeroblob(40) WHERE scope = 'plugin:exa'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AllValues(ctx); err == nil {
		t.Fatal("expected authentication error on tampered secret")
	}
}
