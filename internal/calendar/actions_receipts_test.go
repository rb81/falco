// Tests for the approval receipts the calendar leaves when a held action is
// discarded or superseded by a newer action on the same event.
package calendar

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"falco/internal/approvals"
	"falco/internal/storage"
)

// TestActionDecisionReceipts checks the receipts of a discarded held action
// and of an action superseded by a newer one on the same event.
func TestActionDecisionReceipts(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := &Client{opts: Options{DB: db}}
	// calendar_actions reference a plugin instance; create a minimal one.
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('caldav', '1.0.0', 'calendar', CAST(? AS BLOB), 'src', '{}', 1, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('cal', 'caldav', '1.0.0', 'Cal', 1, 0, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}

	first, err := c.hold(ctx, "cal", OpCreateEvent, []byte(`{"title":"Dentist"}`), "evt-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.hold(ctx, "cal", OpCreateEvent, []byte(`{"title":"Dentist (moved)"}`), "evt-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(ctx, "cal", second); err != nil {
		t.Fatal(err)
	}

	receipts, total, err := approvals.List(ctx, db, approvals.KindCalendar, 50, 0)
	if err != nil || total != 2 || len(receipts) != 2 {
		t.Fatalf("receipts: %v total=%d len=%d", err, total, len(receipts))
	}
	// Newest first: the discard, then the automatic supersede.
	if receipts[0].Decision != approvals.DecisionDiscarded || receipts[0].Source != "calendar_actions:"+strconv.FormatInt(second, 10) {
		t.Fatalf("discard receipt: %+v", receipts[0])
	}
	if receipts[1].Decision != approvals.DecisionSuperseded || receipts[1].Source != "calendar_actions:"+strconv.FormatInt(first, 10) {
		t.Fatalf("supersede receipt: %+v", receipts[1])
	}
	if receipts[1].Note == "" || receipts[1].Summary == "" {
		t.Fatalf("supersede receipt fields: %+v", receipts[1])
	}
}
