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

// WebScraper is the bundled reading plugin: it turns a page the adapter
// fetched into stored, searchable text parts.
//
//go:embed web-scraper.js
var WebScraper string

// WebDAVFiles is the bundled, read/write-capable wrapper for an approved WebDAV collection.
//
//go:embed webdav-files.js
var WebDAVFiles string

// SFTPFiles is the bundled read/write wrapper for an approved, jail-confirmed SFTP account root.
//
//go:embed sftp-files.js
var SFTPFiles string

// caldavAgenda is the card template the CalDAV plugin returns for event lists.
//
//go:embed agenda.html
var caldavAgenda []byte

// SMTP is the bundled outbound email plugin for the channel adapter.
//
//go:embed smtp.js
var SMTP string

// IMAP is the bundled receive-only email plugin for the channel adapter.
//
//go:embed imap.js
var IMAP string

// TTSLocal is the bundled multi-engine text-to-speech voice plugin: the
// Kokoro and Heart engines inside one plugin (runs in the browser).
//
//go:embed tts-local.js
var TTSLocal string

// STTLocal is the bundled multi-engine speech-to-text voice plugin: the
// Moonshine and Whisper engines inside one plugin (runs in the browser).
//
//go:embed stt-local.js
var STTLocal string

// The browser modules of the voice plugins, one file per engine as the
// registry packages them. The host serves them only if they match the hash
// in the plugin's metadata. The two STT engines pin the same module bytes,
// kept in two files so the copies match the registry layout exactly.
var (
	//go:embed module-kokoro.js
	ttsLocalKokoroModule []byte
	//go:embed module-heart.js
	ttsLocalHeartModule []byte
	//go:embed module-moonshine.js
	sttLocalMoonshineModule []byte
	//go:embed module-whisper.js
	sttLocalWhisperModule []byte
)

// CalDAVFiles returns the extra files shipped with the CalDAV plugin (its card
// templates), for installers other than the catalog.
func CalDAVFiles() map[string][]byte { return map[string][]byte{"agenda.html": caldavAgenda} }
