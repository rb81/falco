// This file tests the version 44 step that moves the embedding settings to the
// new engine and provider design: the old model and provider are replaced, the
// day-to-day thread default drops from 4 to 2, every vector is deleted and
// every chunk is queued again.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestUpgradeToV44ResetsEmbeddings upgrades a version 43 database that used the
// old model with a remote provider and checks nothing stale is kept.
func TestUpgradeToV44ResetsEmbeddings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v44.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE embed_settings`,
		`CREATE TABLE embed_settings (
 id INTEGER PRIMARY KEY CHECK(id = 1), enabled INTEGER NOT NULL, model TEXT NOT NULL, dims INTEGER NOT NULL,
 threads INTEGER NOT NULL, reindex_threads INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 1,
 reindexing INTEGER NOT NULL DEFAULT 0, paused INTEGER NOT NULL DEFAULT 0, accelerator TEXT NOT NULL DEFAULT 'auto',
 provider TEXT NOT NULL DEFAULT 'local', remote_url TEXT NOT NULL DEFAULT '', remote_model TEXT NOT NULL DEFAULT '',
 remote_dims INTEGER NOT NULL DEFAULT 0, remote_consent TEXT NOT NULL DEFAULT '', remote_consent_at INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO embed_settings(id, enabled, model, dims, threads, reindex_threads, generation, paused, provider, remote_url, remote_model, remote_dims, remote_consent, remote_consent_at)
 VALUES (1, 1, 'embeddinggemma-2-q8', 256, 4, 6, 7, 1, 'remote', 'https://x.example', 'm', 1536, 'yes', 5)`,
		`INSERT INTO content_items(kind, ref, workspace, title, bytes, chunk_count, truncated, created_at) VALUES ('result', 'r1', '', 't', 1, 2, 0, 'now')`,
		`INSERT INTO content_chunks(item_id, number, text, hash, embed_state) VALUES (1, 1, 'a', '' || hex(zeroblob(32)) || '', 'done'), (1, 2, 'b', '' || hex(zeroblob(32)), 'failed')`,
		`INSERT INTO content_vectors(chunk_id, model, dims, vec) VALUES (1, 'x', 1, x'00000000')`,
		`PRAGMA user_version = 43`,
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
	var model, provider string
	var dims, threads, reindex, gen, reindexing, paused int
	if err := db.QueryRow(`SELECT model, dims, threads, reindex_threads, generation, reindexing, paused, provider FROM embed_settings`).
		Scan(&model, &dims, &threads, &reindex, &gen, &reindexing, &paused, &provider); err != nil {
		t.Fatal(err)
	}
	// Version 45 then retires the model version 44 chose, so the generation moves three times (v46 re-indexes local setups too).
	if model != embedDefaultModel || dims != embedDefaultDims || threads != 2 || reindex != 6 || gen != 10 || reindexing != 1 || paused != 1 || provider != "local" {
		t.Fatalf("settings = %s %d %d %d %d %d %d %s", model, dims, threads, reindex, gen, reindexing, paused, provider)
	}
	var vectors, pending int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM content_vectors), (SELECT count(*) FROM content_chunks WHERE embed_state = 'pending')`).Scan(&vectors, &pending); err != nil {
		t.Fatal(err)
	}
	if vectors != 0 || pending != 2 {
		t.Fatalf("vectors = %d, pending = %d", vectors, pending)
	}
	if _, err := db.Exec(`UPDATE embed_settings SET provider = 'inference', provider_instance = 'inst', provider_model = 'm', provider_dims = 1024`); err != nil {
		t.Fatalf("new provider columns: %v", err)
	}
	if _, err := db.Exec(`UPDATE embed_settings SET provider = 'remote'`); err == nil {
		t.Fatal("the old 'remote' provider must no longer be accepted")
	}
}
