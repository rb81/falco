// This file tests the version 45 step that retires old local embedding models:
// a local setup is moved to the new default and re-indexed, a setup on a
// current model is left alone, and a provider setup keeps its vectors.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// upgradeFrom44 builds a version 44 database with one embedded chunk and the
// given settings, reopens it so the later steps run, and returns the result.
func upgradeFrom44(t *testing.T, model, provider string) (m string, dims, gen, vectors, pending int) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v45.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`UPDATE embed_settings SET model = '` + model + `', dims = 768, provider = '` + provider + `', generation = 3`,
		`INSERT INTO content_items(kind, ref, workspace, title, bytes, chunk_count, truncated, created_at) VALUES ('result', 'r1', '', 't', 1, 1, 0, 'now')`,
		`INSERT INTO content_chunks(item_id, number, text, hash, embed_state) VALUES (1, 1, 'a', hex(zeroblob(32)), 'done')`,
		`INSERT INTO content_vectors(chunk_id, model, dims, vec) VALUES (1, 'x', 1, x'00000000')`,
		`PRAGMA user_version = 44`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = db.Close()
	if db, err = Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.QueryRow(`SELECT model, dims, generation, (SELECT count(*) FROM content_vectors),
 (SELECT count(*) FROM content_chunks WHERE embed_state = 'pending') FROM embed_settings`).Scan(&m, &dims, &gen, &vectors, &pending); err != nil {
		t.Fatal(err)
	}
	return
}

// TestV45RetiredLocalModelIsReplaced checks a local setup on a retired model
// gets the new default and a full re-index.
func TestV45RetiredLocalModelIsReplaced(t *testing.T) {
	m, dims, gen, vectors, pending := upgradeFrom44(t, "qwen3-embedding-0.6b-q8", "local")
	if m != embedDefaultModel || dims != embedDefaultDims || gen != 5 || vectors != 0 || pending != 1 {
		t.Fatalf("got %s %d gen %d vectors %d pending %d", m, dims, gen, vectors, pending)
	}
}

// TestV45CurrentModelIsKept checks a setup already on a current model keeps its model and size.
func TestV45CurrentModelIsKept(t *testing.T) {
	m, dims, gen, vectors, pending := upgradeFrom44(t, "granite-embedding-english-r2-q8", "local")
	// Version 46 then re-indexes every local setup once, so the generation moves by one.
	if m != "granite-embedding-english-r2-q8" || dims != 768 || gen != 4 || vectors != 0 || pending != 1 {
		t.Fatalf("got %s %d gen %d vectors %d pending %d", m, dims, gen, vectors, pending)
	}
}

// TestV45ProviderKeepsVectors checks a provider setup keeps its vectors.
func TestV45ProviderKeepsVectors(t *testing.T) {
	_, _, gen, vectors, pending := upgradeFrom44(t, "qwen3-embedding-0.6b-q8", "inference")
	if gen != 3 || vectors != 1 || pending != 0 {
		t.Fatalf("got gen %d vectors %d pending %d", gen, vectors, pending)
	}
}
