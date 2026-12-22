// Tests that keep generated documents on one design language
// (docs/document-design-language.md): theme.go is the only file in this
// package that may name a colour or a font, and the palette keeps its WCAG
// 2.2 AA contrast (4.5:1 for text, 3:1 for table grid lines).
package documents

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestThemeIsTheOnlyStyleSource fails when any non-test source file outside
// theme.go uses a raw hex colour or a font name. Generators must read the
// look from a Theme value instead.
func TestThemeIsTheOnlyStyleSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	// Raw colours: a '#' hex literal, or a hex value in a colour-bearing
	// attribute (EMU geometry numbers are not colours and stay allowed).
	colour := regexp.MustCompile(`#[0-9a-fA-F]{6}\b|(val|color|fill|lastClr)="[0-9a-fA-F]{6}"`)
	font := regexp.MustCompile(`"(DejaVu|Consolas|Calibri|Arial|Inter)"`)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "theme.go" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatal(err)
		}
		for n, line := range strings.Split(string(b), "\n") {
			// The embedded font family names identify the font files in font/,
			// not a style choice; they are allowed outside theme.go.
			if strings.Contains(line, "pdfFontFamily") || strings.Contains(line, "pdfMonoFamily") {
				continue
			}
			if colour.MatchString(line) {
				t.Errorf("%s:%d uses a raw colour; move it to theme.go: %s", name, n+1, strings.TrimSpace(line))
			}
			if font.MatchString(line) {
				t.Errorf("%s:%d names a font directly; use the theme's Sans/Mono: %s", name, n+1, strings.TrimSpace(line))
			}
		}
	}
}

// luminance is the WCAG relative luminance of a #rrggbb colour.
func luminance(t *testing.T, hex string) float64 {
	t.Helper()
	var c [3]float64
	for i := range c {
		v, err := strconv.ParseUint(hex[2*i:2*i+2], 16, 8)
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

// contrast is the WCAG contrast ratio between two #rrggbb colours.
func contrast(t *testing.T, a, b string) float64 {
	la, lb := luminance(t, a), luminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestThemeContrast checks every text/border pair the presets rely on against
// WCAG 2.2 AA: 4.5:1 for text (the PDF footer is 8pt), 3:1 for table grids.
func TestThemeContrast(t *testing.T) {
	paper := "FFFFFF"
	for name, th := range Themes {
		textPairs := [][2]string{
			{th.Ink, paper}, {th.Muted, paper}, {th.Accent, paper},
			{th.Ink, th.AccentSoft}, {th.Ink, th.Zebra},
		}
		for _, p := range textPairs {
			if p[1] == "" {
				continue
			}
			if r := contrast(t, p[0], p[1]); r < 4.5 {
				t.Errorf("theme %q: %s on %s is %.2f:1, needs 4.5:1", name, p[0], p[1], r)
			}
		}
		if r := contrast(t, th.Border, paper); r < 3 {
			t.Errorf("theme %q: border %s on paper is %.2f:1, needs 3:1", name, th.Border, r)
		}
	}
}

// TestThemeFor checks preset resolution: "" means default, unknown names are
// refused naming the choices.
func TestThemeFor(t *testing.T) {
	th, err := themeFor("")
	if err != nil || th.Name != DefaultThemeName {
		t.Fatalf("themeFor(\"\") = %v, %v", th.Name, err)
	}
	if _, err := themeFor("plain"); err != nil {
		t.Fatalf("themeFor(plain): %v", err)
	}
	_, err = themeFor("neon")
	var fe *FieldError
	if err == nil || !strings.Contains(err.Error(), `"neon"`) {
		t.Fatalf("unknown theme: err=%v", err)
	}
	if !errors.As(err, &fe) || fe.Field != "theme" {
		t.Fatalf("unknown theme must be a FieldError on theme: %v", err)
	}
}
