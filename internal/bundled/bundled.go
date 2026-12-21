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

// ManagedLocalFiles is the bundled, operation-bound wrapper for managed local files.
var ManagedLocalFiles = `/*
---
id: managed-local-files
name: Managed local files
version: 1.0.0
adapter: files
backend: managed-local
purpose: Provide fixed file operations inside a private managed root on this device.
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-20"
licence: MIT
permissions:
  helpers: []
settings: []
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

// WebDAVFiles is the bundled, read/write-capable wrapper for an approved WebDAV collection.
var WebDAVFiles = `/*
---
id: webdav-files
name: WebDAV files
version: 1.0.0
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
    label: Collection URL
    help: The HTTPS collection to review and approve in the host settings.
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

// SFTPFiles is the bundled read-only wrapper for an approved, jail-confirmed SFTP account root.
var SFTPFiles = `/*
---
id: sftp-files
name: SFTP files
version: 1.1.0
adapter: files
backend: sftp
purpose: Read files from one host-approved SFTP account root.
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
    type: integer
    min: 1
    max: 65535
    required: true
  - name: root
    label: Starting directory
    type: string
    required: true
  - name: server_root
    label: Server-enforced account root
    help: The remote account must be jailed to this directory.
    type: string
    required: true
  - name: host_key_sha256
    label: SHA-256 host-key fingerprint
    help: Leave empty to read the server's fingerprint when you review the endpoint. Falco saves it only after you confirm it.
    type: string
    required: false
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

// TTSElevenLabs is a remote text-to-speech voice plugin. The server calls the
// ElevenLabs service with the short spoken text only.
//
//go:embed tts-elevenlabs.js
var TTSElevenLabs string

// The browser modules of the voice plugins. The host serves them only if
// they match the hash in the plugin's metadata.
var (
	//go:embed whisper-module.js
	sttWhisperModule []byte
	//go:embed kokoro-module.js
	ttsKokoroModule []byte
	//go:embed heart-module.js
	ttsHeartModule []byte
)

// CalDAVFiles returns the extra files shipped with the CalDAV plugin (its card
// templates), for installers other than the catalog.
func CalDAVFiles() map[string][]byte { return map[string][]byte{"agenda.html": caldavAgenda} }
