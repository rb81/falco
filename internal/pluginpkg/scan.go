// This file scans plugin source for code that looks dangerous or evasive. It
// reads the text only; nothing is run. The scan is a courtesy to the reader,
// not the protection: the real limit is the sandbox, which gives plugins no
// files, no network except declared hosts and no way to run text as code. The
// scan exists so the user sees a warning before installing something odd.
package pluginpkg

import (
	"net/url"
	"regexp"
	"strings"
)

// Finding is one thing the review wants the user to know. "block" findings
// stop the install; "warn" findings need attention; "info" findings explain.
type Finding struct {
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

// Severity levels of a Finding.
const (
	Block = "block"
	Warn  = "warn"
	Info  = "info"
)

// lex splits JavaScript source into its code (comments and the insides of
// strings blanked out, so patterns match only real code) and the text of each
// string literal. It is deliberately small: it knows comments, quotes,
// template literals with ${} and regular-expression literals, and gives up
// gracefully on anything else.
func lex(src string) (code string, strs []string) {
	b := []byte(src)
	out := make([]byte, len(b))
	copy(out, b)
	blank := func(from, to int) {
		for k := from; k < to && k < len(out); k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
	}
	var (
		prev     byte   // last significant character of code
		word     string // last identifier, to tell `return /x/` from `a / b`
		depth    int    // open { in code
		template []int  // brace depth at which each open ${ returns to the template
	)
	regexAllowed := func() bool {
		// Note what is deliberately missing: '}'. After a close brace a slash
		// is almost always division, and treating it as a regex start would
		// blank the rest of the line — hiding whatever follows it, eval
		// included. Reading it as division only scans more code, which fails
		// closed for a scanner.
		if prev == 0 || strings.IndexByte("(,=:[!&|?{;+-*%<>~^", prev) >= 0 {
			return true
		}
		switch word {
		case "return", "typeof", "case", "in", "of", "delete", "void", "throw", "new", "else", "do":
			return prev != ')' && prev != ']'
		}
		return false
	}
	// scanTemplate reads template text from i until the closing backtick or a ${.
	var scanTemplate func(i int) int
	scanTemplate = func(i int) int {
		start := i
		for i < len(b) {
			switch b[i] {
			case '\\':
				i += 2
				continue
			case '`':
				strs = append(strs, string(b[start:min(i, len(b))]))
				blank(start, i)
				return i + 1
			case '$':
				if i+1 < len(b) && b[i+1] == '{' {
					strs = append(strs, string(b[start:i]))
					blank(start, i)
					template = append(template, depth)
					depth++
					return i + 2
				}
			}
			i++
		}
		blank(start, len(b))
		return len(b)
	}
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			j := i
			for j < len(b) && b[j] != '\n' {
				j++
			}
			blank(i, j)
			i = j
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			end := len(b)
			if j >= 0 {
				end = i + 2 + j + 2
			}
			blank(i, end)
			i = end
		case c == '\'' || c == '"':
			j := i + 1
			for j < len(b) && b[j] != c && b[j] != '\n' {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j, len(b))
			strs = append(strs, string(b[i+1:j]))
			blank(i+1, j)
			i = min(j+1, len(b))
			prev = c
		case c == '`':
			i = scanTemplate(i + 1)
			prev = '`'
		case c == '/' && regexAllowed():
			j, inClass := i+1, false
			for j < len(b) && b[j] != '\n' && (inClass || b[j] != '/') {
				switch b[j] {
				case '\\':
					j++
				case '[':
					inClass = true
				case ']':
					inClass = false
				}
				j++
			}
			j = min(j+1, len(b))
			blank(i+1, j-1)
			i = j
			prev = '/'
		case c == '{':
			depth++
			prev = c
			i++
		case c == '}':
			depth--
			if n := len(template); n > 0 && template[n-1] == depth {
				template = template[:n-1]
				i = scanTemplate(i + 1)
				prev = '`'
				continue
			}
			prev = c
			i++
		case isIdentByte(c):
			j := i
			for j < len(b) && isIdentByte(b[j]) {
				j++
			}
			word = string(b[i:j])
			prev = b[j-1]
			i = j
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		default:
			prev = c
			word = ""
			i++
		}
	}
	return string(out), strs
}

// isIdentByte reports whether c can be part of a JavaScript identifier.
func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// codeRule is one pattern looked for in code with strings and comments removed.
type codeRule struct {
	re       *regexp.Regexp
	severity string
	text     string
	// notAfterWord, when set, skips matches immediately preceded by that word
	// as a whole word. The network rule uses it with "function": a plugin
	// declaring its own operation named fetch is not calling a network API,
	// and the sandbox has no fetch global to call anyway.
	notAfterWord string
}

// pluginRules apply to plugin.js, which runs in the server's sandbox.
var pluginRules = []codeRule{
	{regexp.MustCompile(`(^|[^.\w$])eval\b|\.\s*eval\s*\(`), Block, "Calls eval or passes it around, which runs text as code. Plugins may not do this.", "function"},
	{regexp.MustCompile(`\bnew\s+Function\b|(^|[^.\w$])Function\s*\(|\b(?:globalThis|window|self|global)\s*\.\s*Function\b`), Block, "Builds code from text with Function. Plugins may not do this.", ""},
	{regexp.MustCompile(`\bimport\s*\(`), Block, "Loads code at run time with import(). A plugin must be one self-contained file.", ""},
	{regexp.MustCompile(`(^|[\n;{}])\s*import\s*[\w{*"']`), Block, "Imports other files. A plugin must be one self-contained file.", ""},
	{regexp.MustCompile(`\bWebAssembly\b`), Block, "Uses WebAssembly, which a plugin may not load.", ""},
	{regexp.MustCompile(`\.\s*constructor\b`), Block, "Reaches the code builder through .constructor, a known way around sandboxes.", ""},
	{regexp.MustCompile(`\brequire\s*\(`), Warn, "Calls require(), which does not exist here; the plugin will not work.", ""},
	{regexp.MustCompile(`(^|[^.\w$])fetch\s*\(|\b(XMLHttpRequest|WebSocket|EventSource|importScripts)\b|\bsendBeacon\s*\(`), Warn, "Uses a network feature of its own. Plugins can only connect through the helper, to declared hosts.", "function"},
	{regexp.MustCompile(`\b(globalThis|process|Deno|Bun|Reflect)\b|(^|[^.\w$])(window|self|document)\b`), Warn, "Reaches for the global environment, which is empty in the sandbox.", ""},
	{regexp.MustCompile(`__proto__|\bsetPrototypeOf\b|\bdefineProperty\b`), Warn, "Changes object internals, which is unusual for a plugin.", ""},
	{regexp.MustCompile(`\batob\s*\(`), Warn, "Decodes text from an encoded form. Check that it does not hide code.", ""},
	{regexp.MustCompile(`\bfromCharCode\s*\(\s*(0x[0-9a-fA-F]+|\d+)\s*,`), Warn, "Builds a string from a list of character codes, a common way to hide code.", ""},
}

// moduleRules apply to module.js, which runs in a sandboxed frame in the
// browser. That frame cannot reach the page, cookies or the network, and
// machine-learning code legitimately uses dynamic code, so these only warn.
var moduleRules = []codeRule{
	{regexp.MustCompile(`\beval\s*\(`), Warn, "The browser module calls eval.", ""},
	{regexp.MustCompile(`\bnew\s+Function\b`), Warn, "The browser module builds code with Function.", ""},
	{regexp.MustCompile(`\b(document\.cookie|localStorage|sessionStorage|indexedDB)\b`), Warn, "The browser module touches browser storage.", ""},
	{regexp.MustCompile(`\b(parent|top)\s*\.\s*(postMessage|location|document)\b`), Warn, "The browser module reaches for the page around it.", ""},
}

var (
	urlInText   = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>)\\]+`)
	encodedBlob = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{200,}$`)
	escapeRun   = regexp.MustCompile(`\\(?:x[0-9a-fA-F]{2}|u[0-9a-fA-F]{4})`)
	suspiciousS = map[string]bool{"constructor": true, "__proto__": true, "eval": true, "Function": true}
)

// ScanSource scans one source file for findings, listed once each. name is
// the file's name as the review shows it: empty for the plugin's own source
// (plugin.js), or the module file's name (module.js, module-<engine>.js) for
// a browser voice module, which is scanned with the module rules and whose
// findings carry the name as a label. declaredHosts reports the hosts the
// metadata declares; a mentioned host that is neither declared nor
// unresolvable is a finding.
func ScanSource(src string, name string, declaredHosts func(host string) bool) []Finding {
	code, strs := lex(src)
	// A named file is a browser voice module: it runs in the voice frame, so
	// the module rules apply and findings carry the file's name.
	module := name != ""
	rules, label := pluginRules, ""
	if module {
		rules, label = moduleRules, name+": "
	}
	var out []Finding
	for _, r := range rules {
		if matchRule(code, r) {
			out = append(out, Finding{r.severity, label + r.text})
		}
	}
	longLine, hosts := false, map[string]bool{}
	for _, l := range strings.Split(src, "\n") {
		if len(l) > 20000 && !module {
			longLine = true
		}
	}
	if longLine {
		out = append(out, Finding{Warn, "Has a very long line, which usually means minified or obfuscated code that is hard to review."})
	}
	var blob, escapes, indirect bool
	for _, s := range strs {
		if encodedBlob.MatchString(s) {
			blob = true
		}
		if len(escapeRun.FindAllString(s, -1)) >= 20 {
			escapes = true
		}
		if suspiciousS[s] {
			indirect = true
		}
		for _, m := range urlInText.FindAllString(s, -1) {
			if u, err := url.Parse(m); err == nil && u.Hostname() != "" && !reservedHost(u.Hostname()) && (declaredHosts == nil || !declaredHosts(strings.ToLower(u.Hostname()))) {
				hosts[strings.ToLower(u.Hostname())] = true
			}
		}
	}
	if blob && !module {
		out = append(out, Finding{Warn, "Contains a long block of encoded data. Check that it is not hidden code."})
	}
	if escapes {
		out = append(out, Finding{Warn, label + "Writes text as long runs of character escapes, a common way to hide code."})
	}
	if indirect && !module {
		out = append(out, Finding{Warn, "Uses strings such as \"eval\" or \"constructor\", which can be used to reach blocked features indirectly."})
	}
	for h := range hosts {
		out = append(out, Finding{Warn, label + "Mentions " + h + ", which the metadata does not declare. The sandbox blocks connections to it."})
	}
	sortFindings(out)
	return out
}

// reservedHost reports whether host sits under a top-level domain that can
// never resolve (RFC 2606 reserves ".invalid" for exactly this). Voice modules
// use frame.invalid as a placeholder base address for when no page location
// exists; a host that can never resolve can never receive a connection, so
// mentioning it is not a finding.
func reservedHost(host string) bool {
	return host == "invalid" || strings.HasSuffix(host, ".invalid")
}

// matchRule reports whether the rule's pattern matches the code, skipping
// matches the rule's guard excludes.
func matchRule(code string, r codeRule) bool {
	for _, loc := range r.re.FindAllStringIndex(code, -1) {
		if r.notAfterWord != "" && precededByWord(code, loc[0], r.notAfterWord) {
			continue
		}
		return true
	}
	return false
}

// precededByWord reports whether the text ending at pos ends with the given
// word as a whole word. The network rule uses it to tell a function
// declaration (`function fetch(`) from a call (`fetch(`).
func precededByWord(code string, pos int, word string) bool {
	s := strings.TrimRight(code[:pos], " \t\r\n")
	if !strings.HasSuffix(s, word) {
		return false
	}
	before := s[:len(s)-len(word)]
	return before == "" || !isIdentByte(before[len(before)-1])
}

// sortFindings puts the most serious findings first and keeps order otherwise.
func sortFindings(f []Finding) {
	rank := map[string]int{Block: 0, Warn: 1, Info: 2}
	for i := 1; i < len(f); i++ {
		for j := i; j > 0 && (rank[f[j].Severity] < rank[f[j-1].Severity] || rank[f[j].Severity] == rank[f[j-1].Severity] && f[j].Text < f[j-1].Text); j-- {
			f[j], f[j-1] = f[j-1], f[j]
		}
	}
}
