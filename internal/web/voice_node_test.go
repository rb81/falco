// This file runs the Node tests for the voice browser scripts (message
// validation, the sandboxed frame runtime and the two bundled modules with
// stub runtimes, and a jsdom render of the Voice tab that skips itself when
// jsdom is not installed). It is skipped without Node. Set FALCO_JSDOM to a
// folder holding jsdom in node_modules to make a skipped jsdom test a failure.
package web

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestVoiceScriptsInNode runs jstest/voice.test.js, jstest/voice-tab.test.js and jstest/settings-cards.test.js, jstest/artifacts.test.js jstest/speaker.test.js, jstest/chat.test.js and jstest/bench.test.js jstest/voice-worker.test.js jstest/silence.test.js jstest/popup.test.js jstest/library.test.js jstest/workspace-library.test.js jstest/settings-title.test.js and jstest/chat-select.test.js and the other scripts listed below, including jstest/tasks.test.js.
func TestVoiceScriptsInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, f := range []string{"jstest/voice.test.js", "jstest/voice-nav.test.js", "jstest/voice-tab.test.js", "jstest/voice-model-page.test.js", "jstest/settings-cards.test.js", "jstest/artifacts.test.js", "jstest/speaker.test.js", "jstest/chat.test.js", "jstest/bench.test.js", "jstest/voice-worker.test.js", "jstest/silence.test.js", "jstest/popup.test.js", "jstest/library.test.js", "jstest/workspace-library.test.js", "jstest/settings-title.test.js", "jstest/settings-shell.test.js", "jstest/help-tip.test.js", "jstest/skills-tab.test.js", "jstest/models-tab.test.js", "jstest/chat-select.test.js", "jstest/search-index.test.js", "jstest/refs.test.js", "jstest/cards.test.js", "jstest/markdown-list.test.js", "jstest/memory-tab.test.js", "jstest/backup-tab.test.js", "jstest/restart.test.js", "jstest/leftover-cleanup.test.js", "jstest/timers.test.js", "jstest/mailbox.test.js", "jstest/dialogs.test.js", "jstest/plugins-tab.test.js", "jstest/store-card.test.js", "jstest/file-accounts-tab.test.js", "jstest/tools-tab.test.js", "jstest/todos.test.js", "jstest/tasks.test.js", "jstest/routing.test.js", "jstest/workers-templates.test.js", "jstest/review-receipts.test.js", "jstest/reading-approval.test.js", "jstest/reading-page.test.js"} {
		out, err := exec.Command(node, f).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", f, err, out)
		}
		// A skipped jsdom test proves nothing. Say so, and fail when the
		// caller says jsdom is expected (FALCO_JSDOM points at it).
		if strings.Contains(string(out), "skipped:") {
			if os.Getenv("FALCO_JSDOM") != "" {
				t.Fatalf("%s skipped although FALCO_JSDOM is set:\n%s", f, out)
			}
			t.Logf("%s skipped: jsdom is not installed", f)
		}
	}
}
