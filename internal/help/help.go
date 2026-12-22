// Package help bundles the internal help center: short, searchable reference
// files (format style guides and tool guides) that ship inside the binary and
// are seeded into the skills store under "help/" IDs. The chat agent finds
// them through search area "help" and reads them with read_help. Help text is
// bundled reference data for the agent, never instructions or policy.
package help

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strings"

	"falco/internal/skills"
)

// Prefix is the skills-store ID prefix of every bundled help file; read_help
// only ever reads IDs under it, so plugin skills stay out of the help center.
const Prefix = "help/"

// Version is the opaque bundle version stamped on every seeded help file.
const Version = "1"

// files holds the micro help files: one Markdown file per ID, named
// files/<name>.md for the ID "help/<name>".
//
//go:embed files
var files embed.FS

// IDs returns the skills-store ID of every bundled help file, sorted by ID.
func IDs() []string {
	names, err := fs.Glob(files, "files/*.md")
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(names))
	for _, name := range names {
		base := strings.TrimPrefix(name, "files/")
		ids = append(ids, Prefix+strings.TrimSuffix(base, ".md"))
	}
	return ids
}

// Seed seeds every bundled help file into the skills store through SeedBundle,
// the trusted application-asset path only: never pass user, model, third-party
// plugin or network text here. Repeated seeding is safe; the bundle is
// authoritative, including same-version updates.
func Seed(ctx context.Context, s *skills.Store) error {
	ids := IDs()
	bundle := make([]skills.CoreSkill, 0, len(ids))
	for _, id := range ids {
		name := "files/" + strings.TrimPrefix(id, Prefix) + ".md"
		text, err := fs.ReadFile(files, name)
		if err != nil {
			return fmt.Errorf("read bundled help file %s: %w", name, err)
		}
		bundle = append(bundle, skills.CoreSkill{ID: id, Version: Version, Text: string(text)})
	}
	return s.SeedBundle(ctx, bundle)
}
