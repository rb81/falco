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
