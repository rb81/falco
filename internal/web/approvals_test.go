// Tests for the approval receipts endpoint: listing, kind filter, paging and
// secret redaction.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/approvals"
	"falco/internal/redact"
	"falco/internal/storage"
)

// TestGetApprovalReceipts lists recorded receipts newest first, filters by
// kind and pages.
func TestGetApprovalReceipts(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, r := range []approvals.Receipt{
		{Kind: approvals.KindContact, Source: "contact_changes:1", Summary: "Add ada@example.com", RequestedBy: "agent", Decision: approvals.DecisionApproved},
		{Kind: approvals.KindMessage, Source: "channel_messages:2", Summary: "Send the report", RequestedBy: "agent", Decision: approvals.DecisionDiscarded},
	} {
		if err := approvals.RecordDB(ctx, db, r); err != nil {
			t.Fatal(err)
		}
	}
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{DB: db, Redactor: func() *redact.Redactor { return red }}}
	m := http.NewServeMux()
	s.approvalRoutes(m)

	get := func(path string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: bad json: %v", path, err)
		}
		return w.Code, body
	}

	code, body := get("/api/approval-receipts")
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, body)
	}
	receipts := body["receipts"].([]any)
	if len(receipts) != 2 || body["total"].(float64) != 2 || body["more"].(bool) {
		t.Fatalf("list reply: %v", body)
	}
	first := receipts[0].(map[string]any)
	if first["kind"] != approvals.KindMessage || first["decision"] != approvals.DecisionDiscarded || first["summary"] != "Send the report" {
		t.Fatalf("newest first: %v", first)
	}

	code, body = get("/api/approval-receipts?kind=contact")
	if code != http.StatusOK || body["total"].(float64) != 1 || len(body["receipts"].([]any)) != 1 {
		t.Fatalf("kind filter: %d %v", code, body)
	}

	code, body = get("/api/approval-receipts?limit=1&offset=1")
	if code != http.StatusOK || len(body["receipts"].([]any)) != 1 || body["more"].(bool) {
		t.Fatalf("paging: %d %v", code, body)
	}

	code, _ = get("/api/approval-receipts?limit=0")
	if code != http.StatusOK {
		// limit 0 falls back to the default rather than failing
		t.Fatalf("limit fallback: %d", code)
	}
}

// TestApprovalReceiptsRedactSummaryAndNote checks that a receipt summary or
// note that happens to contain a known secret is scrubbed before the listing
// serves it, the same way the channel message listing scrubs its detail.
func TestApprovalReceiptsRedactSummaryAndNote(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const secret = "unit-test-secret-value"
	if err := approvals.RecordDB(ctx, db, approvals.Receipt{
		Kind: approvals.KindCalendar, Source: "calendar_actions:1",
		Summary:     "Create event: provider echoed " + secret,
		RequestedBy: "agent", Decision: approvals.DecisionApproved,
		Note: "server said " + secret + " in its reply",
	}); err != nil {
		t.Fatal(err)
	}
	red, err := redact.New([]string{secret})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{DB: db, Redactor: func() *redact.Redactor { return red }}}
	m := http.NewServeMux()
	s.approvalRoutes(m)

	r := httptest.NewRequest("GET", "/api/approval-receipts", nil)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("known secret served unredacted: %s", body)
	}
	if !strings.Contains(body, "Create event") {
		t.Fatalf("receipt missing from listing: %s", body)
	}
}
