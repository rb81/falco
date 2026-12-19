// This file wraps a filled card in the small page that the chat shows inside a
// sandboxed frame. The wrapper adds the design tokens (so a card can use
// var(--text), var(--accent) and so on), a plain base style with a slim
// scrollbar, and a base element that makes every link open in a new tab.
package cards

import "strings"

// FrameCSP is the policy sent with a card page. Nothing loads from the
// network, no script runs, forms cannot submit and the page can only be shown
// inside a frame of this site. Inline styles are allowed because the card's
// own CSS is inline.
const FrameCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'; " +
	"frame-ancestors 'self'; sandbox allow-same-origin allow-popups allow-popups-to-escape-sandbox"

// FrameSandbox is the sandbox attribute the chat puts on the frame. It has no
// allow-scripts, so nothing in the card can run and it cannot reach the page,
// its cookies or its storage. allow-same-origin only lets the chat read the
// card's height to size it. Popups let links open a new tab.
const FrameSandbox = "allow-same-origin allow-popups allow-popups-to-escape-sandbox"

// baseStyle is the card page's own style. A card builds on it and should not
// need to reset anything.
const baseStyle = `
:root { color-scheme: light dark; }
*, *::before, *::after { box-sizing: border-box; }
html, body { margin: 0; background: transparent; color: var(--text); }
body { padding: var(--s4); font: var(--t-base)/1.5 var(--sans); overflow-wrap: anywhere; }
h1, h2, h3, h4, p, ul, ol { margin: 0; }
h1, h2, h3, h4 { font-weight: 600; line-height: 1.3; }
a { color: var(--accent); }
img, svg { max-width: 100%; }
* { scrollbar-width: thin; scrollbar-color: var(--control) transparent; }
::-webkit-scrollbar { width: var(--s2); height: var(--s2); }
::-webkit-scrollbar-thumb { background: var(--control); border-radius: var(--r-pill); }
::-webkit-scrollbar-track { background: transparent; }
`

// Frame returns the full page for a filled card. tokens is the design token
// block (see the web package) and body is the output of Render.
func Frame(tokens, body string) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8"><base target="_blank"><style>`)
	b.WriteString(tokens)
	b.WriteString(baseStyle)
	b.WriteString(`</style></head><body>`)
	b.WriteString(body)
	b.WriteString(`</body></html>`)
	return b.String()
}
