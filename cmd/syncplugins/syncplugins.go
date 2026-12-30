// Command syncplugins copies the bundled plugin sources from a falco-plugins
// checkout into internal/bundled and records the commit they came from, so
// falco-plugins is the single source of truth for every first-party plugin
// while Falco still builds and runs from its own repository alone. The
// manifest internal/bundled/sources.txt names the bundled plugins and pins
// the falco-plugins commit the copies were synced from; -check re-verifies
// the copies against the checkout's current committed state, which is what
// CI runs against the registry's latest commit.
//
// Usage (from the falco repository root):
//
//	go run ./cmd/syncplugins -root ../falco-plugins          sync the copies
//	go run ./cmd/syncplugins -root ../falco-plugins -check   fail if copies drift
//
// The falco-plugins checkout must be clean and committed: the pin records a
// commit, so uncommitted edits would be synced under a false pin. See
// docs/plugin-registry.md.
package main

import (
	"flag"
	"fmt"
	"os"
)

// main reads the flags, runs the sync or check and reports any error.
func main() {
	root := flag.String("root", "", "falco-plugins checkout (required)")
	check := flag.Bool("check", false, "do not write; fail if the copies drifted from the pinned commit")
	flag.Parse()
	if *root == "" {
		fmt.Fprintln(os.Stderr, "syncplugins: -root is required")
		os.Exit(2)
	}
	if err := run(*root, *check); err != nil {
		fmt.Fprintln(os.Stderr, "syncplugins:", err)
		os.Exit(1)
	}
}
