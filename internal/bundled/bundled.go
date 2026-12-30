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
var WebDAVFiles = `/*
---
id: webdav-files
name: WebDAV files
version: 1.1.1
adapter: files
backend: webdav
purpose: Provide fixed file operations in one host-approved HTTPS WebDAV collection.
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-20"
licence: MIT
permissions:
  helpers: []
settings:
  - name: root_url
    label: Server address
    help: Your WebDAV server, for example webdav.example.com. Add a folder after it (webdav.example.com/Files) to use only that folder. Some providers start in a read-only top level and give a separate address for your own files (for FastMail, use myfiles.fastmail.com).
    type: url
    required: true
  - name: username
    label: Username
    type: string
  - name: password
    label: Password
    type: secret
---
*/

async function execute(_request, ctx) {
  return await ctx.files.execute();
}

export default {
  list_files: execute,
  read_file: execute,
  search_files: execute,
  write_file: execute,
  replace_file: execute,
  move_file: execute,
  delete_file: execute,
};
`

// SFTPFiles is the bundled read/write wrapper for an approved, jail-confirmed SFTP account root.
var SFTPFiles = `/*
---
id: sftp-files
name: SFTP files
version: 1.4.0
adapter: files
backend: sftp
purpose: Provide fixed file operations in one host-approved SFTP account root.
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-20"
licence: MIT
permissions:
  helpers: []
settings:
  - name: host
    label: Server host
    type: string
    required: true
  - name: port
    label: Server port
    help: Leave blank for the standard port, 22.
    type: integer
    min: 1
    max: 65535
  - name: root
    label: Starting folder
    help: The folder Falco may use, for example /Documents. Leave blank to start at the top of the account.
    type: string
  - name: username
    label: Username
    type: string
    required: true
  - name: password
    label: Password
    type: secret
    required: true
---
*/

async function execute(_request, ctx) {
  return await ctx.files.execute();
}

export default {
  list_files: execute,
  read_file: execute,
  search_files: execute,
  write_file: execute,
  replace_file: execute,
  move_file: execute,
  delete_file: execute,
};
`

// caldavAgenda is the card template the CalDAV plugin returns for event lists.
//
//go:embed caldav-agenda.html
var caldavAgenda []byte

// SMTP is the bundled outbound email plugin for the channel adapter.
//
//go:embed smtp.js
var SMTP string

// IMAP is the bundled receive-only email plugin for the channel adapter.
//
//go:embed imap.js
var IMAP string

// STTWhisper is the bundled speech-to-text voice plugin (runs in the browser).
//
//go:embed stt-whisper.js
var STTWhisper string

// TTSKokoro is the bundled text-to-speech voice plugin (runs in the browser).
//
//go:embed tts-kokoro.js
var TTSKokoro string

// STTMoonshine is a second speech-to-text voice plugin, built for fast live
// speech (runs in the browser; it shares the Whisper plugin's module).
//
//go:embed stt-moonshine.js
var STTMoonshine string

// TTSHeart is a second text-to-speech voice plugin: a tiny, very fast model
// (runs in the browser).
//
//go:embed tts-heart.js
var TTSHeart string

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

// The browser modules of the voice plugins. The host serves them only if
// they match the hash in the plugin's metadata.
var (
	//go:embed whisper-module.js
	sttWhisperModule []byte
	//go:embed kokoro-module.js
	ttsKokoroModule []byte
	//go:embed heart-module.js
	ttsHeartModule []byte
	//go:embed module-kokoro.js
	ttsLocalKokoroModule []byte
	//go:embed module-heart.js
	ttsLocalHeartModule []byte
	//go:embed module-whisper.js
	sttLocalModule []byte
)

// CalDAVFiles returns the extra files shipped with the CalDAV plugin (its card
// templates), for installers other than the catalog.
func CalDAVFiles() map[string][]byte { return map[string][]byte{"agenda.html": caldavAgenda} }
