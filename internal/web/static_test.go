// Tests for the browser scripts. They are plain scripts that share one global
// scope, so two files declaring the same top-level function silently override
// each other; this test catches that.
package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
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
