// Tests source-qualified resolution, fidelity and unavailable originals.
package fileaccess

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/png"
	"path/filepath"
	"testing"

	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/library"
	"falco/internal/results"
	"falco/internal/storage"
)

// TestResolve checks source separation, hashes and deletion semantics.
func TestResolve(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "files.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 1024, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES('c1', 'now')`); err != nil {
		t.Fatal(err)
	}
	lib, att, art := library.New(db), attachments.NewStore(db, rs), artifacts.NewStore(db)
	lf, _, err := lib.Add(ctx, "notes.txt", []byte("hello"), "")
	if err != nil {
		t.Fatal(err)
	}
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	a, err := att.Add(ctx, "c1", "../picture.png", imageBytes.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := artifacts.Prepare([]artifacts.Item{{Data: imageBytes.Bytes()}})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := artifacts.Insert(ctx, tx, "worker", "result", prepared); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	r := New(lib, att, art)
	for _, tc := range []struct {
		ref  Ref
		data []byte
		mime string
	}{
		{Ref{"library", lf.ID}, []byte("hello"), "text/plain"},
		{Ref{"attachment", a.ID}, imageBytes.Bytes(), "image/png"},
		{Ref{"artifact", prepared[0].Meta.ID}, imageBytes.Bytes(), "image/png"},
	} {
		got, err := r.Resolve(ctx, tc.ref)
		sum := sha256.Sum256(tc.data)
		if err != nil || !bytes.Equal(got.Data, tc.data) || got.MIME != tc.mime || got.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("%+v: %+v %v", tc.ref, got, err)
		}
	}
	for _, tc := range []struct {
		ref  Ref
		want error
	}{
		{Ref{"attachment", lf.ID}, ErrNotFound},
		{Ref{"library", a.ID}, ErrNotFound},
		{Ref{"artifact", a.ID}, ErrNotFound},
		{Ref{"other", a.ID}, ErrInvalid},
		{Ref{"library", "../file"}, ErrInvalid},
	} {
		if _, err := r.Resolve(ctx, tc.ref); !errors.Is(err, tc.want) {
			t.Fatalf("%+v: %v", tc.ref, err)
		}
	}
	if _, err := db.Exec(`UPDATE attachment_originals SET mime = 'image/svg+xml' WHERE attachment_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(ctx, Ref{"attachment", a.ID}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("hostile stored type: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM attachment_originals WHERE attachment_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(ctx, Ref{"attachment", a.ID}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("historical image: %v", err)
	}
	if err := lib.Delete(ctx, lf.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(ctx, Ref{"library", lf.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted library file: %v", err)
	}
}
