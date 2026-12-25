// Tests for the approval receipts: recording, listing and the immutability
// the database triggers enforce.
package approvals

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/storage"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestRecordAndList(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	receipts := []Receipt{
		{Kind: KindContact, Source: "contact_changes:1", Summary: "Add ada@example.com", RequestedBy: "agent", Decision: DecisionApproved},
		{Kind: KindMessage, Source: "channel_messages:2", Summary: "Send the report", RequestedBy: "agent", Decision: DecisionDiscarded, Note: "discarded by you"},
		{Kind: KindContact, Source: "contact_changes:3", Summary: "Delete bob", RequestedBy: "agent", Decision: DecisionRejected},
	}
	for _, r := range receipts {
		if err := RecordDB(ctx, db, r); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	list, total, err := List(ctx, db, "", 50, 0)
	if err != nil || total != 3 || len(list) != 3 {
		t.Fatalf("list: %v total=%d len=%d", err, total, len(list))
	}
	if list[0].Source != "contact_changes:3" || list[2].Source != "contact_changes:1" {
		t.Fatalf("receipts are not newest first: %+v", list)
	}
	if list[0].DecidedAt == "" {
		t.Fatal("receipt has no decided_at")
	}
	// The kind filter narrows both the list and the total.
	filtered, total, err := List(ctx, db, KindContact, 50, 0)
	if err != nil || total != 2 || len(filtered) != 2 {
		t.Fatalf("filtered list: %v total=%d len=%d", err, total, len(filtered))
	}
	// Paging walks the list without repeats.
	page, _, err := List(ctx, db, "", 2, 2)
	if err != nil || len(page) != 1 || page[0].Source != "contact_changes:1" {
		t.Fatalf("paged list: %v %+v", err, page)
	}
}

func TestRecordRefusesIncomplete(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if err := RecordDB(ctx, db, Receipt{Kind: KindContact}); err == nil {
		t.Fatal("an incomplete receipt was recorded")
	}
}

func TestReceiptsAreImmutable(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if err := RecordDB(ctx, db, Receipt{Kind: KindMemory, Source: "memories:1", Summary: "Tea", RequestedBy: "agent", Decision: DecisionApproved}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE approval_receipts SET decision = 'rejected' WHERE id = 1`); err == nil ||
		!strings.Contains(err.Error(), "immutable") {
		t.Fatalf("update was not refused: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM approval_receipts WHERE id = 1`); err == nil ||
		!strings.Contains(err.Error(), "immutable") {
		t.Fatalf("delete was not refused: %v", err)
	}
	// The row is untouched after the refused writes.
	list, total, err := List(ctx, db, "", 50, 0)
	if err != nil || total != 1 || list[0].Decision != DecisionApproved {
		t.Fatalf("receipt changed after refused writes: %v %+v", err, list)
	}
}
