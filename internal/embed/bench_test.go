// This file holds small benchmarks that back the cost figures in
// docs/embeddings.md: how much database space one stored vector takes and how
// long the plain scan used by meaning search takes. They need no model.
// Run: go test ./internal/embed -run xxx -bench . -benchtime 1x
package embed

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/storage"
)

// fill stores n chunks, each with a random vector of the given size, in one
// transaction, and returns the database.
func fill(b *testing.B, n, dims int) *sql.DB {
	b.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(b.TempDir(), "falco.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO content_items(id, kind, ref, title, bytes, chunk_count, truncated, created_at) VALUES (1, 'bench', 'r', 't', 0, 0, 0, 'now')`); err != nil {
		b.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	for i := 1; i <= n; i++ {
		v := make([]float32, dims)
		for j := range v {
			v[j] = rng.Float32()
		}
		v, _ = Shorten(v, dims)
		if _, err := tx.Exec(`INSERT INTO content_chunks(id, item_id, number, text, hash, embed_state) VALUES (?, 1, ?, ?, ?, 'done')`, i, i, "x", strings.Repeat("0", 64)); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO content_vectors(chunk_id, model, dims, vec) VALUES (?, 'bench', ?, ?)`, i, dims, Pack(v)); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return db
}

// pages returns the size of the database in bytes.
func pages(b *testing.B, db *sql.DB) int64 {
	b.Helper()
	var count, size int64
	if err := db.QueryRow(`SELECT (SELECT page_count FROM pragma_page_count), (SELECT page_size FROM pragma_page_size)`).Scan(&count, &size); err != nil {
		b.Fatal(err)
	}
	return count * size
}

// BenchmarkVectorStorage reports database bytes per stored vector, including
// the chunk row and indexes, for each supported size.
func BenchmarkVectorStorage(b *testing.B) {
	for _, dims := range []int{768, 256} {
		b.Run(fmt.Sprint(dims), func(b *testing.B) {
			for range b.N {
				base := pages(b, fill(b, 1, dims))
				db := fill(b, 5000, dims)
				b.ReportMetric(float64(pages(b, db)-base)/4999, "bytes/vector")
			}
		})
	}
}

// BenchmarkScan reports the time of one meaning-search scan over 10,000
// stored vectors: read them from the database, unpack and compare each.
func BenchmarkScan(b *testing.B) {
	for _, dims := range []int{768, 256} {
		b.Run(fmt.Sprint(dims), func(b *testing.B) {
			db := fill(b, 10000, dims)
			q := make([]float32, dims)
			q[0] = 1
			b.ResetTimer()
			for range b.N {
				rows, err := db.Query(`SELECT chunk_id, vec FROM content_vectors WHERE model = 'bench' AND dims = ?`, dims)
				if err != nil {
					b.Fatal(err)
				}
				var best float32
				for rows.Next() {
					var id int64
					var blob []byte
					if err := rows.Scan(&id, &blob); err != nil {
						b.Fatal(err)
					}
					v, _ := Unpack(blob)
					best = max(best, Dot(q, v))
				}
				rows.Close()
			}
		})
	}
}
