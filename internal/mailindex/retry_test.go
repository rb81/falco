// This test covers reporting and automatic recovery of mail backfill failures.
package mailindex

import (
	"context"
	"testing"
	"time"
)

// TestBackfillRetriesFailure records a failed source and retries it without a restart.
func TestBackfillRetriesFailure(t *testing.T) {
	db, ctx := setup(t)
	add(t, db, "a", "received", "x@example.com", "retryword")
	if _, err := db.Exec(`CREATE TRIGGER reject_mail_chunk BEFORE INSERT ON content_chunks BEGIN SELECT RAISE(FAIL, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}

	done, failed, _, err := Backfill(ctx, db, 0, 10)
	if err != nil || done != 0 || failed != 1 {
		t.Fatalf("failed backfill: %d %d %v", done, failed, err)
	}
	if n, err := FailureCount(ctx, db); err != nil || n != 1 {
		t.Fatalf("failure count: %d %v", n, err)
	}
	if _, err := db.Exec(`DROP TRIGGER reject_mail_chunk`); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() { RunRetrying(runCtx, db, time.Millisecond, time.Millisecond, nil); close(finished) }()
	defer func() { cancel(); <-finished }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		indexed, _, err := Counts(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if indexed == 1 {
			// The failure row is cleared after the successful source transaction.
			n, err := FailureCount(ctx, db)
			if err != nil || n != 0 {
				t.Fatalf("failure after recovery: %d %v", n, err)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("mail was not indexed on retry")
}

// TestRetryingReportsPassFailure reports failures that happen before messages
// can be processed and therefore cannot be stored against one message.
func TestRetryingReportsPassFailure(t *testing.T) {
	db, _ := setup(t)
	if _, err := db.Exec(`DROP TABLE mail_index_failures`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE channel_messages`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reported, done := make(chan error, 1), make(chan struct{})
	go func() {
		RunRetrying(ctx, db, time.Millisecond, time.Millisecond, func(err error) { reported <- err; cancel() })
		close(done)
	}()
	select {
	case err := <-reported:
		if err == nil {
			t.Fatal("pass failure was not reported")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for error")
	}
	<-done
}
