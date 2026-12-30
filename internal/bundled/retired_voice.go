// This file lists the single-engine local voice plugins that the consolidated
// local voice plugins replace, and the engine inside the new plugin that takes
// over each one's role. The pinned model files are identical and the cache
// version segment is unchanged, so a retired plugin's downloaded models move
// into its engine's folder as they are. The app's startup migration reads this
// mapping; keeping it here keeps plugin names inside the plugins' own package
// (see docs/architecture-rules.md).
package bundled

// RetiredVoiceEngine maps one retired single-engine voice plugin to the
// consolidated plugin and the engine inside it that replace it.
type RetiredVoiceEngine struct {
	Old    string // the retired plugin id
	Plugin string // the consolidated plugin that replaces it
	Engine string // the engine inside that plugin taking over the role
}

// RetiredVoiceEngines lists the four single-engine local voice plugins, in the
// order they were offered.
var RetiredVoiceEngines = []RetiredVoiceEngine{
	{Old: "stt-whisper", Plugin: "stt-local", Engine: "whisper"},
	{Old: "tts-kokoro", Plugin: "tts-local", Engine: "kokoro"},
	{Old: "stt-moonshine", Plugin: "stt-local", Engine: "moonshine"},
	{Old: "tts-heart", Plugin: "tts-local", Engine: "heart"},
}

// RetiredVoicePluginIDs returns the ids of the retired voice plugins, for the
// app's retired-plugin removal at startup.
func RetiredVoicePluginIDs() []string {
	ids := make([]string, 0, len(RetiredVoiceEngines))
	for _, m := range RetiredVoiceEngines {
		ids = append(ids, m.Old)
	}
	return ids
}
