// Tests for the browser scripts. They are plain scripts that share one global
// scope, so two files declaring the same top-level function silently override
// each other; this test catches that.
package web

import (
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
