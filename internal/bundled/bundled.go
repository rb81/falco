// Package bundled embeds the first-party plugin sources that ship with Falco.
package bundled

import _ "embed"

// OpenAICompatible is the bundled inference plugin for OpenAI-compatible endpoints.
//
//go:embed openai-compatible.js
var OpenAICompatible string

// MCP is the bundled plugin for remote MCP servers over Streamable HTTP.
//
//go:embed mcp.js
var MCP string

// CalDAV is the bundled calendar plugin for CalDAV servers (basic authentication).
//
//go:embed caldav.js
var CalDAV string

// SMTP is the bundled outbound email plugin for the channel adapter.
//
//go:embed smtp.js
var SMTP string

// IMAP is the bundled receive-only email plugin for the channel adapter.
//
//go:embed imap.js
var IMAP string
