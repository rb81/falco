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

	"falco/internal/content"
	"falco/internal/skills"
)

// Prefix is the skills-store ID prefix of every bundled help file; read_help
// only ever reads IDs under it, so plugin skills stay out of the help center.
const Prefix = "help/"

// Kind is the reserved content-store kind of every bundled help file. Seeding
// the files into the content store puts their chunks on the embedding queue,
// so the help center is searchable by meaning as well as by keywords.
const Kind = "help"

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

// Seed seeds every bundled help file twice, from the same trusted bundle:
// into the skills store through SeedBundle (the read_help path, under "help/"
// IDs), and into the content store under the reserved Kind (the search path,
// whose chunks the embedding queue vectorizes). Only trusted application
// assets may reach this function: never pass user, model, third-party plugin
// or network text here. Seeding is idempotent and the bundle is
// authoritative, including same-version updates: an unchanged file keeps its
// stored chunks, embed states and vectors and is not re-queued for
// embedding, while a changed file is replaced and re-queued.
func Seed(ctx context.Context, s *skills.Store, c *content.Store) error {
	ids := IDs()
	bundle := make([]skills.CoreSkill, 0, len(ids))
	for _, id := range ids {
		name := "files/" + strings.TrimPrefix(id, Prefix) + ".md"
		text, err := fs.ReadFile(files, name)
		if err != nil {
			return fmt.Errorf("read bundled help file %s: %w", name, err)
		}
		textStr := string(text)
		bundle = append(bundle, skills.CoreSkill{ID: id, Version: Version, Text: textStr})
		if c != nil {
			// SaveBundled is the trusted path for the reserved kind. It skips
			// the write when the stored item is identical, so an unchanged
			// file keeps its chunks and vectors and is not re-embedded; a
			// changed file is replaced and its chunks re-queued.
			if _, err := c.SaveBundled(ctx, content.Item{Kind: Kind, Ref: id, Title: title(id, textStr)}, textStr); err != nil {
				return fmt.Errorf("seed help file %s into content: %w", id, err)
			}
		}
	}
	return s.SeedBundle(ctx, bundle)
}
