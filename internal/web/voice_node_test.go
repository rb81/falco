// This file runs the Node tests for the voice browser scripts (message
// validation, the sandboxed frame runtime and the two bundled modules with
// stub runtimes, and a jsdom render of the Voice tab that skips itself when
// jsdom is not installed). It is skipped without Node.
package web

import (
	"os/exec"
	"testing"
)

// TestVoiceScriptsInNode runs jstest/voice.test.js, jstest/voice-tab.test.js and jstest/settings-cards.test.js, jstest/artifacts.test.js jstest/speaker.test.js, jstest/chat.test.js and jstest/bench.test.js jstest/voice-worker.test.js jstest/silence.test.js jstest/popup.test.js jstest/library.test.js jstest/workspace-library.test.js jstest/settings-title.test.js and jstest/chat-select.test.js.
func TestVoiceScriptsInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, f := range []string{"jstest/voice.test.js", "jstest/voice-tab.test.js", "jstest/settings-cards.test.js", "jstest/artifacts.test.js", "jstest/speaker.test.js", "jstest/chat.test.js", "jstest/bench.test.js", "jstest/voice-worker.test.js", "jstest/silence.test.js", "jstest/popup.test.js", "jstest/library.test.js", "jstest/workspace-library.test.js", "jstest/settings-title.test.js", "jstest/chat-select.test.js"} {
		if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", f, err, out)
		}
	}
}
