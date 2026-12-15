// This file runs modules.test.js, the Node test that loads each bundled voice
// browser module with a stub runtime and checks it works without a Cache API.
// It is skipped without Node.
package bundled

import (
	"os/exec"
	"testing"
)

// TestModulesInNode runs modules.test.js and fails with its output on error.
func TestModulesInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "modules.test.js").CombinedOutput(); err != nil {
		t.Fatalf("modules.test.js: %v\n%s", err, out)
	}
}
