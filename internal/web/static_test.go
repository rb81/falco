// Tests for the browser scripts. They are plain scripts that share one global
// scope, so two files declaring the same top-level function silently override
// each other; this test catches that.
package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestNoDuplicateGlobalFunctions fails if two static scripts declare the same
// top-level function name.
func TestNoDuplicateGlobalFunctions(t *testing.T) {
	entries, err := staticFiles.ReadDir("static")
	if err != nil {
		t.Fatal(err)
	}
	decl := regexp.MustCompile(`(?m)^(?:async )?function ([A-Za-z0-9_$]+)`)
	seen := map[string]string{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		src, err := staticFiles.ReadFile("static/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range decl.FindAllStringSubmatch(string(src), -1) {
			if prev, dup := seen[m[1]]; dup {
				t.Errorf("function %s is declared in both %s and %s", m[1], prev, e.Name())
			}
			seen[m[1]] = e.Name()
		}
	}
}

// TestEveryPageScriptIsServed fails if index.html loads a script that the
// static handler would answer with 404, which leaves its screens broken.
func TestEveryPageScriptIsServed(t *testing.T) {
	page, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := fs.Sub(staticFiles, "static")
	h := (&Server{}).staticHandler(http.FileServerFS(files))
	refs := regexp.MustCompile(`(?:src|href)="(/[^"]+)"`).FindAllStringSubmatch(string(page), -1)
	if len(refs) == 0 {
		t.Fatal("no script or style references found in index.html")
	}
	for _, m := range refs {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, m[1], nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s is referenced by index.html but served with status %d", m[1], rec.Code)
		}
	}
}

// TestSettingsTabIconsAreDistinct fails if two navigation entries share an
// icon or an entry names an icon that does not exist. It checks the three
// lists together: the main navigation (NAV in app.js), the core settings tabs
// (settings.js) and the adapter settings tabs (adapterPages in adapters.go).
func TestSettingsTabIconsAreDistinct(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := staticFiles.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ui := read("ui.js")
	used := map[string]string{}
	// check records one id -> icon use and verifies the icon exists in ICONS.
	check := func(id, ic, where string) {
		t.Helper()
		if prev, dup := used[ic]; dup {
			t.Errorf("navigation entries %s and %s share the icon %q", prev, id, ic)
		}
		used[ic] = id
		if !strings.Contains(ui, "\n  "+ic+": \"") {
			t.Errorf("navigation entry %s (%s) uses the unknown icon %q", id, where, ic)
		}
	}
	for _, m := range regexp.MustCompile(`id: "([a-z]+)", label: "[^"]+", icon: "([a-z]+)"`).FindAllStringSubmatch(read("app.js"), -1) {
		check(m[1], m[2], "main navigation")
	}
	for _, m := range regexp.MustCompile(`id: "([a-z]+)", label: "[^"]+", icon: "([a-z]+)"`).FindAllStringSubmatch(read("settings.js"), -1) {
		check(m[1], m[2], "settings tab")
	}
	adapters, err := os.ReadFile("adapters.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`ID: "([a-z-]+)", Title: "[^"]+", Icon: "([a-z]+)"`).FindAllStringSubmatch(string(adapters), -1) {
		check(m[1], m[2], "adapter tab")
	}
	if len(used) == 0 {
		t.Fatal("no navigation icons found")
	}
}
