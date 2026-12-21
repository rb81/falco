// This file runs openai-compatible.test.js, the Node test that loads the
// bundled openai-compatible plugin with a stub http helper and checks the
// speech (TTS) model listing and audio routing. It is skipped without Node.
package bundled

import (
	"os/exec"
	"testing"
)

// TestOpenAICompatibleInNode runs openai-compatible.test.js and fails with its
// output on error.
func TestOpenAICompatibleInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "openai-compatible.test.js").CombinedOutput(); err != nil {
		t.Fatalf("openai-compatible.test.js: %v\n%s", err, out)
	}
}
