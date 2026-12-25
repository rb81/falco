// These tests run the reading adapter against a small inline test plugin in
// the real plugin runtime: URL normalization, grant checks, the approval
// request flow, fetching (through a fake transport and once through the real
// egress layer against a loopback server), paged reads and the error paths.
package reading

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"falco/internal/bundled"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/records"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

var testEngine *pluginrt.WazeroEngine

// TestMain shares one plugin engine across all tests.
func TestMain(m *testing.M) {
	ctx := context.Background()
	e, err := pluginrt.NewWazeroEngine(ctx, pluginrt.WazeroConfig{})
	if err != nil {
		panic(err)
	}
	testEngine = e
	code := m.Run()
	_ = e.Close(ctx)
	os.Exit(code)
}

// testPlugin is a minimal reading plugin: it strips tags crudely, stores the
// text in small parts and pages through them within the byte budget.
const testPlugin = `/*
---
id: test-reader
name: Test reader
version: 1.0.0
author: Rakan Brahedni
published: "2026-12-26"
adapter: reading
purpose: Test double for the reading adapter.
permissions:
  helpers: [crypto]
records:
  pages:
    fields:
      url: {type: string}
      title: {class: content, type: string}
      text: {class: content, type: string}
      part: {type: number}
      parts: {type: number}
---
*/

function fail(kind, msg) { throw new Error('read_' + kind + ': ' + msg); }

function extract(html) {
  return String(html)
    .replace(/<script[\s\S]*?<\/script>/g, ' ')
    .replace(/<style[\s\S]*?<\/style>/g, ' ')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>')
    .replace(/[ \t]+/g, ' ')
    .replace(/\n\s*\n/g, '\n')
    .trim();
}

async function fetch(req, ctx) {
  const text = extract(req.body || '');
  if (!text) fail('unsupported', 'no readable text');
  const id = 'p1';
  const size = 40;
  const parts = [];
  for (let i = 0; i < text.length; i += size) parts.push(text.slice(i, i + size));
  if (parts.length === 0) parts.push('');
  for (let i = 0; i < parts.length; i++) {
    ctx.records.put('pages', id + ':' + (i + 1), {
      url: String(req.url), title: 'Test page', text: parts[i], part: i + 1, parts: parts.length,
    });
  }
  return { id, title: 'Test page', url: String(req.url), chars: text.length, parts: parts.length, excerpt: text.slice(0, 120) };
}

async function read(req, ctx) {
  const id = String(req.id || '');
  const start = Math.max(1, Number(req.start) || 1);
  const count = Math.max(1, Number(req.count) || 1);
  const maxBytes = Math.max(1, Number(req.max_bytes) || 65536);
  const first = ctx.records.get('pages', id + ':' + start);
  if (!first) fail('not_found', 'no such page part');
  const total = Number(first.parts) || 1;
  const out = [];
  let used = 0;
  for (let i = start; i < start + count && i <= total; i++) {
    const rec = ctx.records.get('pages', id + ':' + i);
    if (!rec) break;
    const text = String(rec.text || '');
    if (used + text.length > maxBytes) break;
    used += text.length;
    out.push({ part: i, text });
  }
  return { title: String(first.title || ''), url: String(first.url || ''), total_parts: total, parts: out };
}

export default { fetch, read };
`

// fixture holds a reading client over a real store with one installed instance.
type fixture struct {
	client *Client
	store  *plugins.Store
	db     *sql.DB
	// inst is the instance ID tests should use: the inline id for the inline test
	// plugin, the auto-created hidden instance for a feature plugin.
	inst string
}

// newFixture builds the stores, installs the test plugin and creates one
// enabled, approved instance. fetch, when non-nil, overrides the egress fetch;
// the instance flags allow plain http and private addresses when set.
func newFixture(t *testing.T, fetch func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error)) *fixture {
	t.Helper()
	return newFixturePlugin(t, testPlugin, fetch, false, false)
}

// newFixtureFlags is newFixture with explicit instance approval flags.
func newFixtureFlags(t *testing.T, fetch func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error), insecure, private bool) *fixture {
	t.Helper()
	return newFixturePlugin(t, testPlugin, fetch, insecure, private)
}

// newFixturePlugin is newFixtureFlags with an explicit plugin source.
func newFixturePlugin(t *testing.T, source string, fetch func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error), insecure, private bool) *fixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	store.SetRecords(records.New(db))
	p, err := store.InstallBuiltIn(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	// A feature plugin already has its hidden instance from the install;
	// the inline test plugin gets one created here like an account plugin.
	inst := "read"
	all, err := store.ListInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	created := false
	for _, in := range all {
		if in.PluginID == p.ID {
			inst = in.ID
			created = true
		}
	}
	if !created {
		if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
			ID: inst, PluginID: p.ID, PluginVersion: p.Version, Name: "Reader", Enabled: true, Deletable: true,
			ApprovePermissions: true, ApproveHTTPInsecure: insecure, ApprovePrivateNet: private,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c := New(testEngine, store, Options{DB: db, FetchURL: fetch, ApprovalWait: 200 * time.Millisecond})
	return &fixture{client: c, store: store, db: db, inst: inst}
}

// htmlResponse is a fake fetch answer carrying one HTML page.
func htmlResponse(body string) func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
	return func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
		return FetchResponse{Status: 200, ContentType: "text/html; charset=utf-8", Body: []byte(body)}, nil
	}
}

func TestNormalizeURL(t *testing.T) {
	cases := []struct {
		raw       string
		allowHTTP bool
		want      string
		wantErr   bool
	}{
		{"https://example.com/path?q=1", false, "https://example.com/path?q=1", false},
		{"https://example.com", false, "https://example.com/", false},
		{"HTTPS://Example.COM:443/a", false, "https://example.com/a", false},
		{"https://example.com:8443/a", false, "https://example.com:8443/a", false},
		{"http://example.com/a", false, "", true},
		{"http://example.com/a", true, "http://example.com/a", false},
		{"ftp://example.com/a", false, "", true},
		{"https://user@example.com/a", false, "", true},
		{"https://example.com/a#frag", false, "", true},
		{"https://exämple.com/a", false, "", true},
		{"https://example.com./a", false, "", true},
		{"https:///a", false, "", true},
		{"not a url", false, "", true},
		{"https://example.com/" + strings.Repeat("a", MaxURLBytes), false, "", true},
	}
	for _, tc := range cases {
		u, err := NormalizeURL(tc.raw, tc.allowHTTP)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeURL(%q) = %q, want error", tc.raw, u.String())
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizeURL(%q): %v", tc.raw, err)
			continue
		}
		if u.String() != tc.want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", tc.raw, u.String(), tc.want)
		}
	}
}

func TestGrantCheckAndRevoke(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, nil)
	u, err := NormalizeURL("https://example.com/a?x=1", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.client.checkGrant(ctx, f.inst, u); err != nil || ok {
		t.Fatalf("grant before any approval: ok=%v err=%v", ok, err)
	}
	// A host grant covers any page on the site.
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "example.com", Port: 443}); err != nil {
		t.Fatal(err)
	}
	g, ok, err := f.client.checkGrant(ctx, f.inst, u)
	if err != nil || !ok || g.Scope != ScopeHost {
		t.Fatalf("host grant check: %+v ok=%v err=%v", g, ok, err)
	}
	other, _ := NormalizeURL("https://example.com/other", false)
	if _, ok, err := f.client.checkGrant(ctx, f.inst, other); err != nil || !ok {
		t.Fatalf("host grant should cover other paths: ok=%v err=%v", ok, err)
	}
	// A page grant covers only the exact address, query included.
	if err := f.client.RevokeGrant(ctx, f.inst, g); err != nil {
		t.Fatal(err)
	}
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopePage, Scheme: "https", Host: "example.com", Port: 443, Path: "/a", Query: "x=1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.client.checkGrant(ctx, f.inst, u); err != nil || !ok {
		t.Fatalf("page grant check: ok=%v err=%v", ok, err)
	}
	different, _ := NormalizeURL("https://example.com/a?x=2", false)
	if _, ok, err := f.client.checkGrant(ctx, f.inst, different); err != nil || ok {
		t.Fatalf("page grant must not cover a different query: ok=%v err=%v", ok, err)
	}
	grants, err := f.client.ListGrants(ctx, f.inst)
	if err != nil || len(grants) != 1 {
		t.Fatalf("ListGrants = %v, %v", grants, err)
	}
	if err := f.client.RevokeGrant(ctx, f.inst, grants[0]); err != nil {
		t.Fatal(err)
	}
	if err := f.client.RevokeGrant(ctx, f.inst, grants[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke twice: %v", err)
	}
}

func TestRequestApprovalIsIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, nil)
	u, _ := NormalizeURL("https://example.com/a", false)
	r1, err := f.client.requestApproval(ctx, f.inst, u)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := f.client.requestApproval(ctx, f.inst, u)
	if err != nil {
		t.Fatal(err)
	}
	if r1.ID != r2.ID {
		t.Fatalf("two requests for one address: %d vs %d", r1.ID, r2.ID)
	}
	pending, err := f.client.PendingRequests(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("PendingRequests = %v, %v", pending, err)
	}
}

func TestDecideRequest(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, nil)
	u, _ := NormalizeURL("https://example.com/a?x=1", false)
	req, err := f.client.requestApproval(ctx, f.inst, u)
	if err != nil {
		t.Fatal(err)
	}
	// Approving with page scope writes an exact grant and a receipt.
	decided, err := f.client.DecideRequest(ctx, req.ID, StatusApproved, ScopePage)
	if err != nil {
		t.Fatal(err)
	}
	if decided.Status != StatusApproved || decided.DecidedAt == "" {
		t.Fatalf("decided request: %+v", decided)
	}
	if _, ok, err := f.client.checkGrant(ctx, f.inst, u); err != nil || !ok {
		t.Fatalf("grant after approval: ok=%v err=%v", ok, err)
	}
	var receipts int
	if err := f.db.QueryRow(`SELECT count(*) FROM approval_receipts WHERE kind = 'reading'`).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("receipts = %d, %v", receipts, err)
	}
	// Deciding again conflicts.
	if _, err := f.client.DecideRequest(ctx, req.ID, StatusApproved, ScopePage); !errors.Is(err, ErrConflict) {
		t.Fatalf("decide twice: %v", err)
	}
	// A second address approved with host scope covers the whole site.
	u2, _ := NormalizeURL("https://other.example/b", false)
	req2, err := f.client.requestApproval(ctx, f.inst, u2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.DecideRequest(ctx, req2.ID, StatusApproved, ScopeHost); err != nil {
		t.Fatal(err)
	}
	anyPage, _ := NormalizeURL("https://other.example/anything", false)
	if _, ok, err := f.client.checkGrant(ctx, f.inst, anyPage); err != nil || !ok {
		t.Fatalf("host grant after approval: ok=%v err=%v", ok, err)
	}
	// Rejecting writes no grant but keeps a receipt.
	u3, _ := NormalizeURL("https://third.example/c", false)
	req3, err := f.client.requestApproval(ctx, f.inst, u3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.DecideRequest(ctx, req3.ID, StatusRejected, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.client.checkGrant(ctx, f.inst, u3); err != nil || ok {
		t.Fatalf("rejected address must have no grant: ok=%v err=%v", ok, err)
	}
	if err := f.db.QueryRow(`SELECT count(*) FROM approval_receipts WHERE kind = 'reading'`).Scan(&receipts); err != nil || receipts != 3 {
		t.Fatalf("receipts = %d, %v", receipts, err)
	}
	// Bad decisions are refused.
	if _, err := f.client.DecideRequest(ctx, req3.ID, "maybe", ""); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("bad decision: %v", err)
	}
}

func TestFetchNeedsApproval(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, htmlResponse("<html><body><p>Hello</p></body></html>"))
	_, err := f.client.Fetch(ctx, "", "https://example.com/a")
	var need *ApprovalNeededError
	if !errors.As(err, &need) {
		t.Fatalf("Fetch without grant: %v", err)
	}
	if !errors.Is(err, ErrNoGrant) {
		t.Fatalf("error should match ErrNoGrant: %v", err)
	}
	if need.URL != "https://example.com/a" || need.RequestID == 0 {
		t.Fatalf("approval detail: %+v", need)
	}
	pending, err := f.client.PendingRequests(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending requests = %v, %v", pending, err)
	}
	// Asking again reuses the same request.
	_, err = f.client.Fetch(ctx, "", "https://example.com/a")
	if !errors.Is(err, ErrNoGrant) {
		t.Fatalf("second Fetch: %v", err)
	}
	pending, _ = f.client.PendingRequests(ctx)
	if len(pending) != 1 {
		t.Fatalf("duplicate requests stacked up: %v", pending)
	}
}

func TestFetchAndReadFlow(t *testing.T) {
	ctx := context.Background()
	body := "<html><head><title>T</title><style>x{}</style></head><body><script>bad()</script><p>Hello world, this is a test page with enough text to span several parts for paging.</p></body></html>"
	f := newFixture(t, htmlResponse(body))
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "example.com", Port: 443}); err != nil {
		t.Fatal(err)
	}
	res, err := f.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != "p1" || res.Title != "Test page" || res.Parts < 2 || res.Chars == 0 || res.Excerpt == "" {
		t.Fatalf("fetch result: %+v", res)
	}
	if strings.Contains(res.Excerpt, "bad()") || strings.Contains(res.Excerpt, "x{}") {
		t.Fatalf("script or style leaked into the text: %q", res.Excerpt)
	}
	// Reading pages through the stored parts.
	page, err := f.client.Read(ctx, "", res.ID, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if page.TotalParts != res.Parts || len(page.Parts) != 2 || page.Parts[0].Part != 1 {
		t.Fatalf("read page: %+v", page)
	}
	if !strings.Contains(page.Parts[0].Text+page.Parts[1].Text, "Hello world") {
		t.Fatalf("read text: %q", page.Parts[0].Text)
	}
	// Reading past the end says so through the plugin's not-found error.
	if _, err := f.client.Read(ctx, "", res.ID, res.Parts+1, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read past the end: %v", err)
	}
	// An unknown id is refused by the adapter before the plugin runs.
	if _, err := f.client.Read(ctx, "", "bad/id", 1, 1); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("bad id: %v", err)
	}
}

func TestReadByteBudget(t *testing.T) {
	ctx := context.Background()
	body := "<p>" + strings.Repeat("word ", 200) + "</p>"
	f := newFixture(t, htmlResponse(body))
	f.client.opts.MaxReadBytes = 50 // smaller than one 40-char part plus the next
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "example.com", Port: 443}); err != nil {
		t.Fatal(err)
	}
	res, err := f.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	page, err := f.client.Read(ctx, "", res.ID, 1, 16)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Parts) != 1 {
		t.Fatalf("budget should limit the parts returned: %+v", page.Parts)
	}
	if page.TotalParts != res.Parts {
		t.Fatalf("total parts should still be reported: %+v", page)
	}
}

func TestFetchErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		fetch func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error)
		url   string
		want  error
	}{
		{"bad url", nil, "ftp://example.com/", ErrInvalidURL},
		{"http not allowed", htmlResponse("x"), "http://example.com/", ErrInvalidURL},
		{"server error", func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
			return FetchResponse{Status: 404, ContentType: "text/html", Body: []byte("nope")}, nil
		}, "https://example.com/a", ErrFetch},
		{"too large", func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
			return FetchResponse{Status: 200, ContentType: "text/html", Body: make([]byte, DefaultMaxFetchBytes+1)}, nil
		}, "https://example.com/a", ErrTooLarge},
		{"binary content type", func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
			return FetchResponse{Status: 200, ContentType: "image/png", Body: []byte("PNG")}, nil
		}, "https://example.com/a", ErrUnsupported},
		{"invalid utf-8", func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
			return FetchResponse{Status: 200, ContentType: "text/html", Body: []byte{0xff, 0xfe}}, nil
		}, "https://example.com/a", ErrUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.fetch)
			if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "example.com", Port: 443}); err != nil {
				t.Fatal(err)
			}
			_, err := f.client.Fetch(ctx, "", tc.url)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Fetch error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestResolveInstance(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, htmlResponse("<p>x</p>"))
	if !f.client.Available(ctx) {
		t.Fatal("Available should be true with one instance")
	}
	// A second instance makes the choice ambiguous.
	inst, err := f.store.GetInstance(ctx, f.inst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "read2", PluginID: inst.PluginID, PluginVersion: inst.PluginVersion, Name: "Reader 2", Enabled: true, Deletable: true,
		ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.resolveInstance(ctx, ""); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("two instances: %v", err)
	}
	if _, err := f.client.resolveInstance(ctx, "read2"); err != nil {
		t.Fatalf("explicit instance: %v", err)
	}
	// A non-reading instance is refused.
	if _, err := f.client.resolveInstance(ctx, f.inst); err != nil {
		t.Fatal(err)
	}
	// Disabling the only selectable instance disables reading.
	if err := f.store.SetEnabled(ctx, f.inst, false); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetEnabled(ctx, "read2", false); err != nil {
		t.Fatal(err)
	}
	if f.client.Available(ctx) {
		t.Fatal("Available should be false with every instance disabled")
	}
	if _, err := f.client.resolveInstance(ctx, ""); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled: %v", err)
	}
}

// TestFetchThroughEgress runs fetches through the real egress layer against
// loopback servers (the instance opts into private addresses and plain
// http): a plain fetch, a same-host redirect that follows, and a cross-host
// redirect that needs the target approved first.
func TestFetchThroughEgress(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body><p>Hello from the real egress path.</p></body></html>")
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/page", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f := newFixtureFlags(t, nil, true, true)
	u, err := NormalizeURL(srv.URL+"/page", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: u.Scheme, Host: u.Host, Port: u.Port}); err != nil {
		t.Fatal(err)
	}
	res, err := f.client.Fetch(ctx, "", srv.URL+"/page")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Excerpt, "Hello from the real egress path") {
		t.Fatalf("egress fetch result: %+v", res)
	}
	// A same-host redirect is followed within the host grant.
	res2, err := f.client.Fetch(ctx, "", srv.URL+"/redir")
	if err != nil {
		t.Fatalf("same-host redirect should follow: %v", err)
	}
	if !strings.Contains(res2.Excerpt, "Hello from the real egress path") {
		t.Fatalf("redirect target content: %+v", res2)
	}
	// A cross-host redirect records an approval request for the target and
	// stops; approving that host lets the fetch through.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<p>the other host</p>")
	}))
	t.Cleanup(other.Close)
	mux.HandleFunc("/cross", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/page", http.StatusFound)
	})
	_, err = f.client.Fetch(ctx, "", srv.URL+"/cross")
	var need *ApprovalNeededError
	if !errors.As(err, &need) || need.URL != other.URL+"/page" {
		t.Fatalf("cross-host redirect should need approval for the target: %v", err)
	}
	pending, err := f.client.PendingRequests(ctx)
	if err != nil || len(pending) != 1 || pending[0].URL != other.URL+"/page" {
		t.Fatalf("pending request for the redirect target: %v %v", pending, err)
	}
	ou, err := NormalizeURL(other.URL+"/page", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: ou.Scheme, Host: ou.Host, Port: ou.Port}); err != nil {
		t.Fatal(err)
	}
	res3, err := f.client.Fetch(ctx, "", srv.URL+"/cross")
	if err != nil {
		t.Fatalf("approved cross-host redirect should follow: %v", err)
	}
	if !strings.Contains(res3.Excerpt, "the other host") {
		t.Fatalf("cross-host target content: %+v", res3)
	}
}

// TestBundledWebScraper runs the real bundled scraper plugin through the
// adapter: HTML extraction, storage, paged reads and a re-fetch that replaces
// the stored page instead of leaving stale parts behind.
func TestBundledWebScraper(t *testing.T) {
	ctx := context.Background()
	page := `<html><head><title>Example &amp; Test</title><style>.x{color:red}</style></head>
<body><script>trackUser()</script><h1>Main heading</h1><p>First &lt;paragraph&gt; with &amp; entities.</p>
<ul><li>one</li><li>two</li></ul><p>See <a href="https://example.com/more">the more page</a>.</p></body></html>`
	f := newFixturePlugin(t, bundled.WebScraper, htmlResponse(page), false, false)
	if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "example.com", Port: 443}); err != nil {
		t.Fatal(err)
	}
	res, err := f.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "Example & Test" {
		t.Fatalf("title = %q", res.Title)
	}
	if strings.Contains(res.Excerpt, "trackUser") || strings.Contains(res.Excerpt, "color:red") {
		t.Fatalf("script or style leaked: %q", res.Excerpt)
	}
	if !strings.Contains(res.Excerpt, "# Main heading") || !strings.Contains(res.Excerpt, "- one") {
		t.Fatalf("structure lost: %q", res.Excerpt)
	}
	if !strings.Contains(res.Excerpt, "the more page (https://example.com/more)") {
		t.Fatalf("link text lost: %q", res.Excerpt)
	}
	// Reading returns the same text in whole parts.
	read, err := f.client.Read(ctx, "", res.ID, 1, 16)
	if err != nil {
		t.Fatal(err)
	}
	if read.TotalParts != res.Parts || len(read.Parts) == 0 {
		t.Fatalf("read: %+v", read)
	}
	joined := ""
	for _, p := range read.Parts {
		joined += p.Text
	}
	if !strings.Contains(joined, "First <paragraph> with & entities.") {
		t.Fatalf("entities not decoded: %q", joined)
	}
	// A re-fetch of the same address replaces the page: a shorter page leaves
	// no stale parts behind. First store a page long enough to span parts.
	long := "<html><body><p>" + strings.Repeat("filler text for paging. ", 4000) + "</p></body></html>"
	f.client.opts.FetchURL = htmlResponse(long)
	longRes, err := f.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if longRes.Parts < 2 {
		t.Fatalf("long page should span parts, got %d", longRes.Parts)
	}
	if longRes.ID != res.ID {
		t.Fatalf("re-fetch changed the page id: %q vs %q", longRes.ID, res.ID)
	}
	short := "<html><body><p>Short again.</p></body></html>"
	f.client.opts.FetchURL = htmlResponse(short)
	res2, err := f.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if res2.ID != res.ID {
		t.Fatalf("re-fetch changed the page id: %q vs %q", res2.ID, res.ID)
	}
	if res2.Parts != 1 {
		t.Fatalf("short re-fetch should need one part, got %d", res2.Parts)
	}
	if _, err := f.client.Read(ctx, "", res.ID, longRes.Parts, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale part survived the re-fetch: %v", err)
	}
	read2, err := f.client.Read(ctx, "", res2.ID, 1, 16)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read2.Parts[0].Text, "Short again.") {
		t.Fatalf("re-fetched text: %q", read2.Parts[0].Text)
	}
	// Plain text passes through untouched.
	f.client.opts.FetchURL = func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
		return FetchResponse{Status: 200, ContentType: "text/plain; charset=utf-8", Body: []byte("line one\nline two")}, nil
	}
	res3, err := f.client.Fetch(ctx, "", "https://example.com/plain")
	if err != nil {
		t.Fatal(err)
	}
	read3, err := f.client.Read(ctx, "", res3.ID, 1, 16)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read3.Parts[0].Text, "line one\nline two") {
		t.Fatalf("plain text altered: %q", read3.Parts[0].Text)
	}
}

// TestRedirectPolicy checks the redirect rules with a fake transport: a
// same-host redirect follows within the host grant, a cross-host redirect
// records an approval request for the target, and a loop stops at the hop
// limit.
func TestRedirectPolicy(t *testing.T) {
	ctx := context.Background()
	hostGrant := func(f *fixture) {
		t.Helper()
		if err := f.client.addGrant(ctx, f.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "example.com", Port: 443}); err != nil {
			t.Fatal(err)
		}
	}

	// Same-host relative redirect: followed, two fetches in total.
	calls := 0
	f := newFixture(t, func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
		calls++
		if calls == 1 {
			return FetchResponse{}, &RedirectError{Location: "/new"}
		}
		return FetchResponse{Status: 200, ContentType: "text/html", Body: []byte("<p>the new page</p>")}, nil
	})
	hostGrant(f)
	res, err := f.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
	if calls != 2 || !strings.Contains(res.Excerpt, "the new page") {
		t.Fatalf("followed redirect: calls=%d result=%+v", calls, res)
	}

	// Cross-host redirect: approval request for the target, then follows once
	// that host is approved.
	calls = 0
	f2 := newFixture(t, func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
		calls++
		if calls == 1 {
			return FetchResponse{}, &RedirectError{Location: "https://other.example/x"}
		}
		return FetchResponse{Status: 200, ContentType: "text/html", Body: []byte("<p>other host page</p>")}, nil
	})
	hostGrant(f2)
	_, err = f2.client.Fetch(ctx, "", "https://example.com/a")
	var need *ApprovalNeededError
	if !errors.As(err, &need) || need.URL != "https://other.example/x" {
		t.Fatalf("cross-host redirect: %v", err)
	}
	pending, err := f2.client.PendingRequests(ctx)
	if err != nil || len(pending) != 1 || pending[0].URL != "https://other.example/x" {
		t.Fatalf("pending for target: %v %v", pending, err)
	}
	if err := f2.client.addGrant(ctx, f2.inst, Grant{Scope: ScopeHost, Scheme: "https", Host: "other.example", Port: 443}); err != nil {
		t.Fatal(err)
	}
	res2, err := f2.client.Fetch(ctx, "", "https://example.com/a")
	if err != nil || !strings.Contains(res2.Excerpt, "other host page") {
		t.Fatalf("after approval: %v %+v", err, res2)
	}

	// A redirect loop stops at the hop limit.
	f3 := newFixture(t, func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
		return FetchResponse{}, &RedirectError{Location: "/loop"}
	})
	hostGrant(f3)
	if _, err := f3.client.Fetch(ctx, "", "https://example.com/a"); !errors.Is(err, ErrRedirect) {
		t.Fatalf("redirect loop: %v", err)
	}
}

// TestFetchWaitsForDecision checks the held-action semantics: a fetch on an
// unapproved address blocks until the owner decides, then continues — on
// approval it fetches and returns the page, on rejection it returns plain
// feedback, and on timeout it returns the approval-needed feedback.
func TestFetchWaitsForDecision(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, htmlResponse("<p>the approved page</p>"))
	f.client.opts.ApprovalWait = 5 * time.Second

	type outcome struct {
		res FetchResult
		err error
	}
	fetchAsync := func(rawURL string) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			res, err := f.client.Fetch(ctx, "", rawURL)
			done <- outcome{res, err}
		}()
		return done
	}
	waitRequest := func() Request {
		t.Helper()
		for i := 0; i < 100; i++ {
			pending, _ := f.client.PendingRequests(ctx)
			if len(pending) > 0 {
				return pending[len(pending)-1]
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no pending request while the fetch waits")
		return Request{}
	}

	// Approval wakes the fetch, which then succeeds and returns the page.
	done := fetchAsync("https://example.com/wait")
	req := waitRequest()
	if _, err := f.client.DecideRequest(ctx, req.ID, StatusApproved, ScopePage); err != nil {
		t.Fatal(err)
	}
	select {
	case o := <-done:
		if o.err != nil {
			t.Fatalf("after approval: %v", o.err)
		}
		if !strings.Contains(o.res.Excerpt, "the approved page") {
			t.Fatalf("result after approval: %+v", o.res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fetch did not wake on approval")
	}

	// Rejection wakes the fetch with a decline.
	done = fetchAsync("https://example.com/declined")
	req = waitRequest()
	if _, err := f.client.DecideRequest(ctx, req.ID, StatusRejected, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case o := <-done:
		if !errors.Is(o.err, ErrDeclined) {
			t.Fatalf("after rejection: %v", o.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fetch did not wake on rejection")
	}

	// No decision within the wait returns the approval-needed feedback.
	f.client.opts.ApprovalWait = 50 * time.Millisecond
	_, err := f.client.Fetch(ctx, "", "https://example.com/slow")
	var need *ApprovalNeededError
	if !errors.As(err, &need) {
		t.Fatalf("timeout: %v", err)
	}
}
