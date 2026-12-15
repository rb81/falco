// This file runs the Node test for the voice browser scripts (message
// validation and the sandboxed frame runtime). It is skipped without Node.
package web

import (
	"os/exec"
	"testing"
)

// TestVoiceScriptsInNode runs jstest/voice.test.js.
func TestVoiceScriptsInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "jstest/voice.test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
