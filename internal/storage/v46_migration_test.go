// This file tests the version 46 step: vectors get a piece number so a chunk
// can hold several, a local setup is re-indexed, and provider vectors are kept
// as piece 0.
package storage

import "testing"

// TestV46ChunkHoldsSeveralVectors checks the new key allows one vector per
// piece and still refuses a repeated piece.
func TestV46ChunkHoldsSeveralVectors(t *testing.T) {
	db, err := Open(t.Context(), t.TempDir()+"/v46.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range []string{
		`INSERT INTO content_items(kind, ref, workspace, title, bytes, chunk_count, truncated, created_at) VALUES ('result', 'r1', '', 't', 1, 1, 0, 'now')`,
		`INSERT INTO content_chunks(item_id, number, text, hash, embed_state) VALUES (1, 1, 'a', hex(zeroblob(32)), 'done')`,
		`INSERT INTO content_vectors(chunk_id, piece, model, dims, vec) VALUES (1, 0, 'x', 1, x'00000000'), (1, 1, 'x', 1, x'00000000')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO content_vectors(chunk_id, piece, model, dims, vec) VALUES (1, 1, 'x', 1, x'00000000')`); err == nil {
		t.Fatal("a repeated piece was accepted")
	}
	if _, err := db.Exec(`DELETE FROM content_chunks WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&n)
	if n != 0 {
		t.Fatalf("vectors outlived their chunk: %d", n)
	}
}
