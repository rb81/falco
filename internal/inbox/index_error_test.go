// This test checks reporting when the chat indexing worker cannot use storage.
package inbox_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/storage"
)

// TestChatIndexerReportsStorageFailure reports errors without leaking retries.
func TestChatIndexerReportsStorageFailure(t *testing.T) {
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reported, done := make(chan error, 1), make(chan struct{})
	go func() {
		inbox.RunChatIndex(ctx, db, func(err error) { reported <- err; cancel() })
		close(done)
	}()
	select {
	case err := <-reported:
		if err == nil {
			t.Fatal("index failure was not reported")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for error")
	}
	<-done
}
