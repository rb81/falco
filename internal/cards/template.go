// This file checks and fills card templates. A template is an HTML snippet
// (no html, head or body tags) with inline CSS and {{placeholders}}. It never
// holds data; data is a JSON object that is filled in when the card is drawn.
//
// The filling is done by Go's html/template, which escapes every value for the
// place it lands in (text, attribute, CSS, link). Links keep only http, https
// and mailto here; Render then keeps only https. On top of that Lint rejects anything active or external. Lint is
// a lexical check that gives authors fast feedback; the real defence is the
// sandboxed frame and its content security policy (see frame.go).
package cards

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"regexp"
	"sort"
	"strings"
	"text/template/parse"
	"unicode/utf8"
)

// Limits for templates and data.
const (
	MaxTemplateBytes = 32 << 10
	MaxDataBytes     = 64 << 10
	MaxRenderBytes   = 256 << 10
	MinHeight        = 40
	MaxHeight        = 1600
	// AutoHeight is stored when no height was declared. Any frame this tall
	// would be cut to a square anyway, so the chat reads it as "fit the content".
	AutoHeight = MaxHeight
)

// ErrInvalid marks a template or data the cards package refuses.
var ErrInvalid = errors.New("cards: invalid")

// invalid builds an ErrInvalid with a plain-language reason.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Finding is one lint result. Errors stop a template being used; warnings are
// shown to the person installing it.
type Finding struct {
	Level   string `json:"level"` // "error" or "warn"
	Message string `json:"message"`
}

// forbidden lists the lexical patterns a template may never contain.
var forbidden = []struct {
	re  *regexp.Regexp
	msg string
}{
	{regexp.MustCompile(`(?i)<\s*/?\s*(script|iframe|frame|frameset|object|embed|applet|form|input|button|textarea|select|option|link|meta|base|html|head|body|title|noscript|template|dialog|audio|video|source|track|portal|foreignobject|use|animate|animatetransform|set)\b`),
		"uses a tag that is not allowed (scripts, frames, forms, form controls, document tags, media, active SVG)"},
	{regexp.MustCompile(`(?i)[\s"'/]on[a-z]+\s*=`), "has an event handler attribute"},
	{regexp.MustCompile(`(?i)(javascript|vbscript|livescript)\s*:`), "uses a script URL"},
	{regexp.MustCompile(`(?i)data\s*:\s*(text/html|application|image/svg)`), "uses a data URL that can carry a document"},
	{regexp.MustCompile(`(?i)@import\b|@font-face\b|@namespace\b`), "uses @import, @font-face or @namespace"},
	{regexp.MustCompile(`(?i)url\s*\(\s*["']?\s*(https?:|//|ftp:|file:|blob:)`), "loads an external resource with url()"},
	{regexp.MustCompile(`(?i)\b(src|srcset|poster|action|formaction|background|data|ping|xlink:href)\s*=\s*["']?\s*(https?:|//|ftp:|file:|blob:)`), "loads an external resource"},
	{regexp.MustCompile(`(?i)expression\s*\(|-moz-binding|behavior\s*:`), "uses legacy active CSS"},
	{regexp.MustCompile(`(?i)http-equiv|srcdoc\s*=`), "uses http-equiv or srcdoc"},
}

// hrefRe finds a link target (href, xlink:href) and captures its value.
var hrefRe = regexp.MustCompile(`(?is)\bhref\s*=\s*("[^"]*"|'[^']*'|[^\s>]*)`)

// httpsTarget reports whether a link value is an https URL.
func httpsTarget(v string) bool {
	v = strings.Trim(v, "\"'")
	v = strings.TrimLeftFunc(html.UnescapeString(v), func(r rune) bool { return r <= ' ' })
	return len(v) >= 8 && strings.EqualFold(v[:8], "https://")
}

// checkLinks requires every link written in the template to be an https URL or
// a placeholder that is filled from data (Render checks those values).
func checkLinks(src string) error {
	for _, m := range hrefRe.FindAllStringSubmatch(src, -1) {
		v := strings.TrimLeft(strings.Trim(m[1], "\"'"), " \t\r\n")
		if strings.HasPrefix(v, "{{") || httpsTarget(v) {
			continue
		}
		return invalid("template has a link that is not https; links must start with https://")
	}
	return nil
}

// onlyHTTPSLinks drops every link target in filled output that is not an
// https URL, because html/template also lets http and mailto through.
func onlyHTTPSLinks(out string) string {
	return hrefRe.ReplaceAllStringFunc(out, func(m string) string {
		if httpsTarget(hrefRe.FindStringSubmatch(m)[1]) {
			return m
		}
		return ""
	})
}

// borderRe finds a border on the page itself or on the outermost element; the
// chat draws the one border around a card.
var borderRe = regexp.MustCompile(`(?is)(?:^|[}>\s])(?:html|body|:root|\.card|\.widget|\.root|\*)\s*\{[^}]*\bborder(?:-[a-z]+)*\s*:\s*[^;}]*\b[1-9]`)

// allowedFuncs are the only functions a template may call.
var allowedFuncs = map[string]bool{"len": true, "eq": true, "ne": true, "lt": true, "le": true, "gt": true, "ge": true, "and": true, "or": true, "not": true}

// Info describes a template that passed the check.
type Info struct {
	// Fields are the top-level data keys the template reads, sorted.
	Fields   []string  `json:"fields"`
	Findings []Finding `json:"findings,omitempty"`
}

// Lint checks a template and reports what it reads. A non-nil error means the
// template is not allowed; its message says why in plain words.
func Lint(src string) (Info, error) {
	if len(src) == 0 || len(src) > MaxTemplateBytes {
		return Info{}, invalid("template must be 1 to %d bytes", MaxTemplateBytes)
	}
	if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		return Info{}, invalid("template must be valid text")
	}
	for _, f := range forbidden {
		if f.re.MatchString(src) {
			return Info{}, invalid("template %s", f.msg)
		}
	}
	if err := checkLinks(src); err != nil {
		return Info{}, err
	}
	fields, err := walkTemplate(src)
	if err != nil {
		return Info{}, err
	}
	// Parsing as html/template also finds context mistakes before first use.
	t, err := template.New("card").Parse(src)
	if err != nil {
		return Info{}, invalid("template does not parse: %v", err)
	}
	if err := t.Execute(&bytes.Buffer{}, emptyData(fields)); err != nil {
		return Info{}, invalid("template cannot be filled: %v", err)
	}
	info := Info{Fields: fields}
	if borderRe.MatchString(src) {
		info.Findings = append(info.Findings, Finding{"warn", "draws a border on the outermost element; the chat already draws one around each card"})
	}
	return info, nil
}

// emptyData is a data object with every field present and empty, used to
// prove a template can run.
func emptyData(fields []string) map[string]any {
	m := make(map[string]any, len(fields))
	for _, f := range fields {
		m[f] = nil
	}
	return m
}

// walkTemplate parses the template text and returns the top-level data keys
// it reads. It rejects variables, nested loops and functions outside the list.
func walkTemplate(src string) ([]string, error) {
	funcs := map[string]any{}
	for name := range allowedFuncs {
		funcs[name] = func() {}
	}
	trees, err := parse.Parse("card", src, "{{", "}}", funcs)
	if err != nil {
		return nil, invalid("template does not parse: %v", err)
	}
	if len(trees) != 1 {
		return nil, invalid("template cannot define other templates")
	}
	w := walker{fields: map[string]bool{}}
	if err := w.node(trees["card"].Root, 0, false); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(w.fields))
	for f := range w.fields {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, nil
}

// walker collects field names while it checks a parse tree.
type walker struct{ fields map[string]bool }

// node checks one parse node. loops counts enclosing range blocks and scoped
// says whether a bare .field refers to a loop item (or with value) instead of
// the top-level data.
func (w *walker) node(n parse.Node, loops int, scoped bool) error {
	switch n := n.(type) {
	case nil:
		return nil
	case *parse.ListNode:
		if n == nil {
			return nil
		}
		for _, c := range n.Nodes {
			if err := w.node(c, loops, scoped); err != nil {
				return err
			}
		}
	case *parse.TextNode, *parse.CommentNode:
	case *parse.ActionNode:
		return w.pipe(n.Pipe, loops, scoped)
	case *parse.IfNode:
		return w.branch(&n.BranchNode, loops, scoped, scoped)
	case *parse.WithNode:
		return w.branch(&n.BranchNode, loops, scoped, true)
	case *parse.RangeNode:
		if loops >= 1 {
			return invalid("template nests loops; use one level of {{range}}")
		}
		if err := w.pipe(n.Pipe, loops, scoped); err != nil {
			return err
		}
		if err := w.node(n.List, loops+1, true); err != nil {
			return err
		}
		return w.node(n.ElseList, loops, scoped)
	default:
		return invalid("template uses an action that is not allowed")
	}
	return nil
}

// branch checks an if or with block: the condition in the current scope, the
// body in the body scope and the else part in the current scope.
func (w *walker) branch(b *parse.BranchNode, loops int, scoped, bodyScoped bool) error {
	if err := w.pipe(b.Pipe, loops, scoped); err != nil {
		return err
	}
	if err := w.node(b.List, loops, bodyScoped); err != nil {
		return err
	}
	return w.node(b.ElseList, loops, scoped)
}

// pipe checks a pipeline: no variables, only allowed functions, and records
// top-level field reads.
func (w *walker) pipe(p *parse.PipeNode, loops int, scoped bool) error {
	if p == nil {
		return nil
	}
	if len(p.Decl) > 0 {
		return invalid("template uses variables, which are not allowed")
	}
	for _, c := range p.Cmds {
		for _, a := range c.Args {
			switch a := a.(type) {
			case *parse.FieldNode:
				if !scoped && len(a.Ident) > 0 {
					w.fields[a.Ident[0]] = true
				}
			case *parse.IdentifierNode:
				if !allowedFuncs[a.Ident] {
					return invalid("template calls %q, which is not allowed", a.Ident)
				}
			case *parse.PipeNode:
				if err := w.pipe(a, loops, scoped); err != nil {
					return err
				}
			case *parse.ChainNode, *parse.VariableNode:
				return invalid("template uses a form that is not allowed")
			}
		}
	}
	return nil
}

// ParseData decodes card data: one JSON object within the size limit.
func ParseData(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > MaxDataBytes {
		return nil, invalid("data must be 1 to %d bytes of JSON", MaxDataBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, invalid("data must be a JSON object")
	}
	// Anything after the object, even a stray bracket, is refused.
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalid("data must be a single JSON object")
	}
	return m, nil
}

// capWriter stops a runaway template by failing once the output is too long.
type capWriter struct {
	buf bytes.Buffer
	max int
}

// Write appends to the buffer or fails when the cap would be passed.
func (c *capWriter) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		return 0, errors.New("output too large")
	}
	return c.buf.Write(p)
}

// Render fills a template with data and returns the card's HTML fragment.
// The template is checked again, so a stored row can never skip the rules.
// A key the data lacks reads as empty.
func Render(src string, data map[string]any) (string, error) {
	info, err := Lint(src)
	if err != nil {
		return "", err
	}
	t, err := template.New("card").Parse(src)
	if err != nil {
		return "", invalid("template does not parse: %v", err)
	}
	full := make(map[string]any, len(data)+len(info.Fields))
	for _, f := range info.Fields {
		full[f] = nil
	}
	for k, v := range data {
		full[k] = v
	}
	w := &capWriter{max: MaxRenderBytes}
	if err := t.Execute(w, full); err != nil {
		return "", invalid("card could not be filled: %v", err)
	}
	return onlyHTTPSLinks(strings.ReplaceAll(w.buf.String(), "<no value>", "")), nil
}
