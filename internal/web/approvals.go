// This file serves the approval receipts: the immutable record of past
// approval decisions, listed newest first for the Review page's Decided
// section. Receipts are written by the stores that decide approvals (see
// internal/approvals); this file only reads them.
package web

import (
	"net/http"

	"falco/internal/approvals"
)

// approvalRoutes registers the receipt endpoints.
func (s *Server) approvalRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/approval-receipts", s.getApprovalReceipts)
}

// getApprovalReceipts lists receipts newest first, optionally narrowed to one
// kind, paged by limit (default 50, at most 200) and offset. The reply carries
// the page, the total count and whether another page follows.
func (s *Server) getApprovalReceipts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind := q.Get("kind")
	if len(kind) > 32 {
		s.fail(w, http.StatusBadRequest, "bad kind")
		return
	}
	limit := intParam(r, "limit", 50, 1, 200)
	offset := intParam(r, "offset", 0, 0, 1<<20)
	receipts, total, err := approvals.List(r.Context(), s.d.DB, kind, limit, offset)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load approval receipts")
		return
	}
	s.json(w, http.StatusOK, map[string]any{
		"receipts": receipts, "total": total, "more": offset+len(receipts) < total,
	})
}
