// Tests for card templates, rendering, the frame, plugin card collection and
// the saved-template store.
package cards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/storage"
)

// testDB opens a fresh migrated database.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "cards.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

const goodTemplate = `<style>.t{font-weight:600}</style><div class="t">{{.title}}</div>{{if .url}}<a href="{{.url}}">open</a>{{end}}{{range .rows}}<p>{{.name}}</p>{{end}}`

// TestLintRejects checks that active, external and malformed templates fail.
func TestLintRejects(t *testing.T) {
	bad := map[string]string{
		"script":       `<script>alert(1)</script>`,
		"iframe":       `<iframe src="x"></iframe>`,
		"form":         `<form><input></form>`,
		"handler":      `<div onclick="x()">a</div>`,
		"js url":       `<a href="javascript:alert(1)">a</a>`,
		"import":       `<style>@import "x.css";</style>`,
		"external url": `<style>div{background:url(https://x.test/a.png)}</style>`,
		"external img": `<img src="https://x.test/a.png">`,
		"html tag":     `<html><body>x</body></html>`,
		"base":         `<base href="https://x.test/">`,
		"variable":     `{{$x := .a}}{{$x}}`,
		"call":         `{{call .f}}`,
		"template":     `{{template "x"}}`,
		"define":       `{{define "x"}}a{{end}}`,
		"nested range": `{{range .a}}{{range .b}}x{{end}}{{end}}`,
		"unknown func": `{{printf "%s" .a}}`,
		"empty":        ``,
		"unclosed":     `{{if .a}}x`,
		"too big":      strings.Repeat("a", MaxTemplateBytes+1),
	}
	for name, src := range bad {
		if _, err := Lint(src); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

// TestLintAccepts checks a normal template and its field list.
func TestLintAccepts(t *testing.T) {
	info, err := Lint(goodTemplate)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(info.Fields, ","); got != "rows,title,url" {
		t.Fatalf("fields = %q", got)
	}
	info, err = Lint(`<style>body{border:1px solid red}</style>x`)
	if err != nil || len(info.Findings) == 0 {
		t.Fatalf("want a border warning, got %v %v", info, err)
	}
}

// TestRenderEscapes checks that values are escaped and links are filtered.
func TestRenderEscapes(t *testing.T) {
	data := map[string]any{
		"title": `<img src=x onerror=alert(1)>`,
		"url":   "javascript:alert(1)",
		"rows":  []any{map[string]any{"name": "a&b"}},
	}
	out, err := Render(goodTemplate, data)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<img", "javascript:"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q: %s", bad, out)
		}
	}
	if !strings.Contains(out, "a&amp;b") {
		t.Errorf("value not escaped: %s", out)
	}
	out, err = Render(goodTemplate, map[string]any{"title": "x", "url": "https://example.com/a?b=1"})
	if err != nil || !strings.Contains(out, `href="https://example.com/a?b=1"`) {
		t.Fatalf("https link lost: %v %s", err, out)
	}
	out, _ = Render(goodTemplate, map[string]any{"title": "x"})
	if strings.Contains(out, "no value") || strings.Contains(out, "<a") {
		t.Errorf("missing data should read as empty: %s", out)
	}
}

// TestRenderOutputCap checks that a template cannot produce unbounded output.
func TestRenderOutputCap(t *testing.T) {
	rows := make([]any, 5000)
	for i := range rows {
		rows[i] = map[string]any{"name": strings.Repeat("x", 100)}
	}
	if _, err := Render(`{{range .rows}}<p>{{.name}}</p>{{end}}`, map[string]any{"rows": rows}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

// TestParseData checks the data rules.
func TestParseData(t *testing.T) {
	for _, bad := range []string{``, `[]`, `null`, `"x"`, `{"a":1} {"b":2}`, `{`} {
		if _, err := ParseData([]byte(bad)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: want ErrInvalid, got %v", bad, err)
		}
	}
	if _, err := ParseData([]byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
}

// TestFrame checks the page wrapper keeps links in new tabs and the policy is closed.
func TestFrame(t *testing.T) {
	page := Frame(":root{--text:#000}", "<p>x</p>")
	if !strings.Contains(page, `<base target="_blank">`) || !strings.Contains(page, "<p>x</p>") {
		t.Fatal(page)
	}
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'self'", "form-action 'none'"} {
		if !strings.Contains(FrameCSP, want) {
			t.Errorf("CSP lacks %q", want)
		}
	}
	if strings.Contains(FrameSandbox, "allow-scripts") {
		t.Fatal("scripts must never be allowed in a card")
	}
}

// fakePlugins serves one template.
type fakePlugins struct{}

// PluginTemplate returns the good template for plugin p, template "t".
func (fakePlugins) PluginTemplate(_ context.Context, id, version, name string) (PluginTemplate, bool, error) {
	if id == "p" && version == "1.0.0" && name == "t" {
		return PluginTemplate{HTML: goodTemplate, Height: 5000, Plugin: "Plug"}, true, nil
	}
	return PluginTemplate{}, false, nil
}

// TestPluginCardsFlow checks extraction, storage, the agent note and limits.
func TestPluginCardsFlow(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	svc := NewService(db, fakePlugins{}, func(context.Context, string) (string, error) { return "conv1", nil },
		func(s string) (string, error) { return strings.ReplaceAll(s, "SECRET", "[hidden]"), nil })
	cctx, col := WithCollector(ctx)
	reply := `{"events":[],"cards":[{"template":"t","label":"Today [x]","data":{"title":"Hi SECRET"}},{"template":"nope","data":{}},{"template":"t","data":[1]}]}`
	out := Extract(cctx, "p", "1.0.0", []byte(reply))
	if strings.Contains(string(out), "cards") || !strings.Contains(string(out), "events") {
		t.Fatalf("cards not stripped: %s", out)
	}
	note := svc.Finish(cctx, col, "w1")
	if !strings.Contains(note, "](card:") || !strings.Contains(note, "2 card(s)") {
		t.Fatalf("note = %q", note)
	}
	list, err := svc.List(ctx, "conv1")
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v %v", list, err)
	}
	c, err := svc.Get(ctx, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Height != MaxHeight || c.Label != "Today x" || strings.Contains(string(c.Data), "SECRET") || c.Source != "plugin:Plug" {
		t.Fatalf("card = %+v data=%s", c, c.Data)
	}
	if _, err := svc.Get(ctx, strings.Repeat("0", 32)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if got := Extract(ctx, "p", "1.0.0", []byte(`{"a":1}`)); string(got) != `{"a":1}` {
		t.Fatalf("plain reply changed: %s", got)
	}
	var nilSvc *Service
	if nilSvc.Finish(ctx, col, "w") != "" {
		t.Fatal("nil service must add nothing")
	}
}

// TestAgentTemplates covers add, edit, delete, show and the limits.
func TestAgentTemplates(t *testing.T) {
	ctx := context.Background()
	svc := NewService(testDB(t), nil, nil, nil)
	if _, err := svc.SaveTemplate(ctx, "Bad Name", "", goodTemplate, 0, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("name: %v", err)
	}
	if _, err := svc.SaveTemplate(ctx, "weather", "", "<script>1</script>", 0, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("lint: %v", err)
	}
	tpl, err := svc.SaveTemplate(ctx, "weather", "Weather", goodTemplate, 200, false)
	if err != nil || len(tpl.Fields) != 3 {
		t.Fatalf("add: %+v %v", tpl, err)
	}
	if _, err := svc.SaveTemplate(ctx, "weather", "", goodTemplate, 0, false); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := svc.SaveTemplate(ctx, "other", "", goodTemplate, 0, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("edit missing: %v", err)
	}
	if _, err := svc.SaveTemplate(ctx, "weather", "Weather 2", "<b>{{.x}}</b>", 100, true); err != nil {
		t.Fatal(err)
	}
	card, err := svc.Show(ctx, "c1", "weather", "", 0, "Now", json.RawMessage(`{"x":"sunny"}`))
	if err != nil || card.Source != AgentSource || card.Height != 100 {
		t.Fatalf("show: %+v %v", card, err)
	}
	if _, err := svc.Show(ctx, "c1", "", "<i>{{.x}}</i>", 0, "", json.RawMessage(`{"x":1}`)); err != nil {
		t.Fatalf("one-time: %v", err)
	}
	if _, err := svc.Show(ctx, "c1", "weather", "<i>x</i>", 0, "", json.RawMessage(`{}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("both: %v", err)
	}
	if _, err := svc.Show(ctx, "c1", "gone", "", 0, "", json.RawMessage(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if list, _ := svc.Templates(ctx, false); len(list) != 1 || list[0].HTML != "" {
		t.Fatalf("list: %+v", list)
	}
	if err := svc.DeleteTemplate(ctx, "weather"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTemplate(ctx, "weather"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	for i := 0; i < MaxTemplates; i++ {
		if _, err := svc.SaveTemplate(ctx, "t"+strings.Repeat("a", i%5)+string(rune('a'+i/5)), "", "x", 0, false); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, err := svc.SaveTemplate(ctx, "extra", "", "x", 0, false); !errors.Is(err, ErrLimit) {
		t.Fatalf("limit: %v", err)
	}
}

// secretSvc is a service whose redactor hides the text SECRET and "q\"z".
func secretSvc(t *testing.T) *Service {
	return NewService(testDB(t), nil, nil, func(s string) (string, error) {
		return strings.NewReplacer("SECRET", "[hidden]", `q"z`, "[hidden]").Replace(s), nil
	})
}

// TestRedactionSurvivesEncodingAndCleaning checks secrets are removed even when
// JSON escapes, label cleaning or the label cut would have hidden them.
func TestRedactionSurvivesEncodingAndCleaning(t *testing.T) {
	ctx := context.Background()
	svc := secretSvc(t)
	data := json.RawMessage(`{"a":"q\"z","b":"\u0053ECRET","c":{"SECRET":["SECRET"]}}`)
	c, err := svc.Show(ctx, "conv", "", "<p>{{.a}}{{.b}}</p>", 0, "x"+strings.Repeat("y", MaxLabelBytes-1)+"SEC[RET]", data)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"SECRET", `q\"z`, "SEC"} {
		if strings.Contains(string(c.Data), bad) || strings.Contains(c.Label, bad) {
			t.Fatalf("%q leaked: data=%s label=%s", bad, c.Data, c.Label)
		}
	}
	h, err := svc.Show(ctx, "conv", "", "<p>SECRET</p>", 0, "", json.RawMessage(`{}`))
	if err != nil || strings.Contains(h.HTML, "SECRET") {
		t.Fatalf("one-time html not redacted: %v %q", err, h.HTML)
	}
	tpl, err := svc.SaveTemplate(ctx, "t", "about SECRET", "<p>SECRET</p>", 0, false)
	got, _ := svc.GetTemplate(ctx, "t")
	if err != nil || strings.Contains(tpl.Description+got.HTML+got.Description, "SECRET") {
		t.Fatalf("saved template not redacted: %v %+v", err, got)
	}
}

// TestLinksMustBeHTTPS checks static and filled links are https only.
func TestLinksMustBeHTTPS(t *testing.T) {
	for _, src := range []string{`<a href="http://x.test">x</a>`, `<a href='mailto:a@b.test'>x</a>`, `<a href="/x">x</a>`, `<a href=ftp://x>x</a>`} {
		if _, err := Lint(src); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s should be refused, got %v", src, err)
		}
	}
	if _, err := Lint(`<a href="https://x.test/{{.id}}">x</a><a href="{{.u}}">y</a>`); err != nil {
		t.Fatal(err)
	}
	out, err := Render(`<a href="{{.u}}">y</a>`, map[string]any{"u": "http://x.test/"})
	if err != nil || strings.Contains(out, "href") {
		t.Fatalf("http link kept: %q %v", out, err)
	}
	out, _ = Render(`<a href="{{.u}}">y</a>`, map[string]any{"u": "https://x.test/"})
	if !strings.Contains(out, `href="https://x.test/"`) {
		t.Fatalf("https link lost: %q", out)
	}
}

// TestParseDataTrailing checks stray text after the object is refused.
func TestParseDataTrailing(t *testing.T) {
	for _, raw := range []string{`{} }`, `{} {}`, `{} x`, `{}]`} {
		if _, err := ParseData([]byte(raw)); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
	if _, err := ParseData([]byte(`{} `)); err != nil {
		t.Fatal(err)
	}
}
