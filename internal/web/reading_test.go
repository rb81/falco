// These tests exercise the web-reading API end to end at the handler level:
// creating an account, deciding an address request into a grant, listing,
// revoking and deleting (grants go with the account).
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"falco/internal/bundled"
	"falco/internal/plugins"
	"falco/internal/reading"
	"falco/internal/records"
	"falco/internal/storage"
)

// readingTestServer builds a Server with a real plugin store, the bundled
// scraper installed and a reading client over the same database.
func readingTestServer(t *testing.T) (*Server, *plugins.Store, *reading.Client) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "reading.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, nil)
	store.SetRecords(records.New(db))
	if _, err := store.InstallBuiltIn(ctx, bundled.WebScraper); err != nil {
		t.Fatal(err)
	}
	rd := reading.New(nil, store, reading.Options{DB: db})
	return &Server{d: Deps{DB: db, Plugins: store, Reading: rd}}, store, rd
}

// callJSON runs one handler with a JSON body and decodes the reply. pathVals
// sets the route path values a direct handler call would not get from a mux.
func callJSON(t *testing.T, h http.HandlerFunc, method, target, body string, pathVals ...string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(pathVals); i += 2 {
		req.SetPathValue(pathVals[i], pathVals[i+1])
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// insertRequest writes one pending address request row, the way an agent
// fetch without a grant would have recorded it.
func insertRequest(t *testing.T, s *Server, instanceID, rawURL string) int64 {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	port := 443
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.d.DB.Exec(`INSERT INTO reading_requests(instance_id, url, scheme, host, port, path, query, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', 'now')`,
		instanceID, rawURL, u.Scheme, u.Hostname(), port, u.EscapedPath(), u.RawQuery)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestReadingAPI(t *testing.T) {
	ctx := context.Background()
	s, store, rd := readingTestServer(t)

	// Creating an account without approval is refused.
	code, _ := callJSON(t, s.createReading, "POST", "/api/reading",
		`{"id":"wr","name":"Web reader","plugin_id":"web-scraper"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("create without approve: %d", code)
	}
	// With approval it is created at the adapter's default access level.
	code, created := callJSON(t, s.createReading, "POST", "/api/reading",
		`{"id":"wr","name":"Web reader","plugin_id":"web-scraper","approve":true}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	if created["access"] != "read" {
		t.Fatalf("default access = %v", created["access"])
	}

	// An address request decided with page scope writes an exact grant.
	pageReq := insertRequest(t, s, "wr", "https://example.com/a?x=1")
	if _, err := rd.DecideRequest(ctx, pageReq, "approved", "page"); err != nil {
		t.Fatal(err)
	}
	code, listed := callJSON(t, s.getReading, "GET", "/api/reading", "")
	if code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	accounts := listed["reading"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("accounts: %v", accounts)
	}
	grants := accounts[0].(map[string]any)["grants"].([]any)
	if len(grants) != 1 || grants[0].(map[string]any)["scope"] != "page" {
		t.Fatalf("grants: %v", grants)
	}

	// The pending list shows an undecided request, and the decide endpoint
	// settles it with host scope.
	hostReq := insertRequest(t, s, "wr", "https://other.example/b")
	code, pending := callJSON(t, s.getReadingRequests, "GET", "/api/reading-requests", "")
	if code != http.StatusOK || len(pending["requests"].([]any)) != 1 {
		t.Fatalf("pending: %d %v", code, pending)
	}
	code, decided := callJSON(t, s.decideReadingRequest, "POST", "/api/reading-requests/"+strconv.FormatInt(hostReq, 10)+"/decide",
		`{"decision":"approved","scope":"host"}`, "id", strconv.FormatInt(hostReq, 10))
	if code != http.StatusOK || decided["status"] != "approved" {
		t.Fatalf("decide: %d %v", code, decided)
	}
	// Deciding again conflicts.
	code, _ = callJSON(t, s.decideReadingRequest, "POST", "/api/reading-requests/"+strconv.FormatInt(hostReq, 10)+"/decide",
		`{"decision":"rejected"}`, "id", strconv.FormatInt(hostReq, 10))
	if code != http.StatusConflict {
		t.Fatalf("decide twice: %d", code)
	}

	// Revoking a grant removes it.
	grantsNow, err := rd.ListGrants(ctx, "wr")
	if err != nil || len(grantsNow) != 2 {
		t.Fatalf("grants before revoke: %v %v", grantsNow, err)
	}
	body, _ := json.Marshal(grantsNow[0])
	code, _ = callJSON(t, s.revokeReadingGrant, "DELETE", "/api/reading/wr/grants", string(body), "id", "wr")
	if code != http.StatusNoContent {
		t.Fatalf("revoke: %d", code)
	}
	grantsNow, _ = rd.ListGrants(ctx, "wr")
	if len(grantsNow) != 1 {
		t.Fatalf("grants after revoke: %v", grantsNow)
	}

	// Deleting the account removes its grants and requests with it.
	code, _ = callJSON(t, s.deleteReading, "DELETE", "/api/reading/wr", "", "id", "wr")
	if code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if _, err := store.GetInstance(ctx, "wr"); err == nil {
		t.Fatal("instance still exists after delete")
	}
	var n int
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM reading_grants`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("grants after account delete = %d, %v", n, err)
	}
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM reading_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("requests after account delete = %d, %v", n, err)
	}
}
