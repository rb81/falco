// Tests that keep the web UI on its design language (docs/design-language.md):
// the stylesheet must use tokens rather than raw colours, sizes and radii, and
// the colour tokens must keep their WCAG 2.2 AA contrast in light and dark.
package web

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// cssParts returns the stylesheet split into the token section (everything
// before the first real rule) and the rules that follow it.
func cssParts(t *testing.T) (tokens, rules string) {
	t.Helper()
	b, err := staticFiles.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "*, *::before")
	if i < 0 {
		t.Fatal("app.css: cannot find end of token section")
	}
	return s[:i], s[i:]
}

// TestStylesheetUsesTokens fails on raw colours, font sizes or radii outside
// the token section.
func TestStylesheetUsesTokens(t *testing.T) {
	_, rules := cssParts(t)
	colour := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(`)
	size := regexp.MustCompile(`font-size:\s*([^;}]+)`)
	radius := regexp.MustCompile(`border-radius:\s*([^;}]+)`)
	zeros := regexp.MustCompile(`^(0\s*)*$`)
	radiusToken := regexp.MustCompile(`var\(--r-[a-z0-9]+\)`)
	for n, line := range strings.Split(rules, "\n") {
		if colour.MatchString(line) {
			t.Errorf("app.css rule line %d uses a raw colour; use a token: %s", n+1, strings.TrimSpace(line))
		}
		for _, m := range size.FindAllStringSubmatch(line, -1) {
			if v := strings.TrimSpace(m[1]); !strings.HasPrefix(v, "var(--t-") && !strings.HasSuffix(v, "em") && v != "inherit" {
				t.Errorf("app.css rule line %d: font-size %q is not a type token", n+1, v)
			}
		}
		for _, m := range radius.FindAllStringSubmatch(line, -1) {
			v := strings.TrimSpace(m[1])
			if rest := strings.TrimSpace(radiusToken.ReplaceAllString(v, "")); !zeros.MatchString(rest) && v != "50%" && v != "inherit" {
				t.Errorf("app.css rule line %d: border-radius %q is not a radius token", n+1, v)
			}
		}
	}
}

// luminance is the WCAG relative luminance of a #rrggbb colour.
func luminance(t *testing.T, hex string) float64 {
	t.Helper()
	var c [3]float64
	for i := range c {
		v, err := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		if err != nil {
			t.Fatalf("bad colour %q", hex)
		}
		f := float64(v) / 255
		if f <= 0.03928 {
			c[i] = f / 12.92
		} else {
			c[i] = math.Pow((f+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

// ratio is the WCAG contrast ratio between two colours.
func ratio(t *testing.T, a, b string) float64 {
	la, lb := luminance(t, a), luminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestPaletteContrast checks the text and non-text colour pairs the design
// language relies on, in both colour schemes, against WCAG 2.2 AA (4.5:1 for
// text, 3:1 for control borders, focus rings and status graphics).
func TestPaletteContrast(t *testing.T) {
	tokens, _ := cssParts(t)
	i := strings.Index(tokens, "@media (prefers-color-scheme: dark)")
	if i < 0 {
		t.Fatal("no dark token set")
	}
	def := regexp.MustCompile(`--([a-z0-9-]+):\s*(#[0-9a-fA-F]{6})`)
	load := func(s string) map[string]string {
		m := map[string]string{}
		for _, x := range def.FindAllStringSubmatch(s, -1) {
			m[x[1]] = x[2]
		}
		return m
	}
	light := load(tokens[:i])
	dark := load(tokens[i:])
	for k, v := range light { // dark overrides light; everything else is shared
		if _, ok := dark[k]; !ok {
			dark[k] = v
		}
	}
	type pair struct {
		fg, bg string
		min    float64
	}
	var pairs []pair
	for _, bg := range []string{"bg", "side", "surface", "raised", "hover"} {
		pairs = append(pairs, pair{"text", bg, 4.5}, pair{"muted", bg, 4.5})
	}
	for _, bg := range []string{"surface", "bg", "side", "raised", "accent-soft"} {
		pairs = append(pairs, pair{"accent", bg, 4.5})
	}
	for _, bg := range []string{"accent-soft", "ok-soft", "warn-soft"} {
		pairs = append(pairs, pair{"text", bg, 4.5}, pair{"muted", bg, 4.5})
	}
	pairs = append(pairs,
		pair{"on-ink", "ink", 4.5}, pair{"on-accent", "accent", 4.5}, pair{"on-bad", "bad", 4.5}, pair{"on-bad", "warn-solid", 4.5},
		pair{"ok", "ok-soft", 4.5}, pair{"warn", "warn-soft", 4.5}, pair{"bad", "bad-soft", 4.5}, pair{"info", "info-soft", 4.5},
		pair{"ok", "surface", 4.5}, pair{"warn", "surface", 4.5}, pair{"bad", "surface", 4.5}, pair{"info", "surface", 4.5},
		pair{"control", "surface", 3}, pair{"control", "bg", 3}, pair{"control", "side", 3}, pair{"control", "raised", 3},
		pair{"focus", "surface", 3}, pair{"focus", "bg", 3}, pair{"focus", "side", 3},
		pair{"ink", "surface", 3}, pair{"ok-solid", "surface", 3}, pair{"warn-solid", "surface", 3},
	)
	for name, p := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, c := range pairs {
			fg, bg := p[c.fg], p[c.bg]
			if fg == "" || bg == "" {
				t.Errorf("%s: token --%s or --%s is missing", name, c.fg, c.bg)
				continue
			}
			if r := ratio(t, fg, bg); r < c.min {
				t.Errorf("%s: --%s on --%s is %.2f:1, needs %.1f:1", name, c.fg, c.bg, r, c.min)
			}
		}
	}
}

// TestScriptClassesExist fails when a script builds an element with a CSS
// class the stylesheet does not define, which is how dead or misspelt classes
// (and so unstyled, inconsistent screens) creep in. Classes that are only
// toggled by state or built from a prefix are listed in dynamic.
func TestScriptClassesExist(t *testing.T) {
	css, err := staticFiles.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`\.([a-zA-Z][a-zA-Z0-9_-]*)`).FindAllStringSubmatch(string(css), -1) {
		defined[m[1]] = true
	}
	// Names with no rule of their own: hooks, state flags and prefixes.
	dynamic := map[string]bool{
		"active": true, "al-": true, "live": true, "list": true, "label": true, "x": true, "bad": true, "ok": true,
		"warn": true, "info": true, "pend": true, "tail": true, "steps-lead": true, "report-slot": true, "task-usage": true,
		"brand-name": true, "light-text": true, "combo-input": true, "msg": true, "light-": true, "conv-": true, "meter-": true, "small": true,
		"primary": true, "ghost": true, "danger": true, "end": true, "between": true, "big": true, "tab-name": true, "tab-sub": true,
	}
	entries, err := staticFiles.ReadDir("static")
	if err != nil {
		t.Fatal(err)
	}
	attr := regexp.MustCompile(`class: *"([^"]+)"`)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".js") && !strings.HasSuffix(e.Name(), ".html") {
			continue
		}
		src, err := staticFiles.ReadFile("static/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		if strings.HasSuffix(e.Name(), ".html") {
			attr = regexp.MustCompile(`class="([^"]+)"`)
		} else {
			attr = regexp.MustCompile(`class: *"([^"]+)"`)
		}
		for _, m := range attr.FindAllStringSubmatch(text, -1) {
			for _, c := range strings.Fields(m[1]) {
				if !defined[c] && !dynamic[c] {
					t.Errorf("%s uses class %q that app.css does not define", e.Name(), c)
				}
			}
		}
	}
}
