// Tests for the chat agent's internal-tool skills: load_skill is offered only
// when configured with a valid binding, lists the bound skill IDs, returns the
// seeded core text, and ignores map entries that do not name a known internal
// orchestrator tool.
package orchestrator

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"falco/internal/skills"
)

// skillsLoopFixture builds a loop whose skills store shares the fixture
// database, seeded with one skill and bound with the given skill-to-tool map.
func skillsLoopFixture(t *testing.T, m map[string]string) (*Loop, *sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	})
	base, db, conv := loopFixture(t, model, loopConfig())
	store := skills.New(db)
	if err := store.SeedBundle(ctx, []skills.CoreSkill{
		{ID: "document-create", Version: "1", Text: "core rules text"},
	}); err != nil {
		t.Fatal(err)
	}
	loop, err := NewLoop(ctx, db, base.gateway, model, loopConfig(), WithSkills(store, m))
	if err != nil {
		t.Fatal(err)
	}
	return loop, db, conv
}

// loadSkillDescription returns the description of the load_skill descriptor,
// or "" when the loop does not offer it.
func loadSkillDescription(t *testing.T, l *Loop) string {
	t.Helper()
	tools, err := l.tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "load_skill" {
			return tool.Description
		}
	}
	return ""
}

// TestInternalSkillListedAndLoaded checks a configured skill ID appears in
// load_skill's description and its seeded core text comes back on dispatch.
func TestInternalSkillListedAndLoaded(t *testing.T) {
	ctx := context.Background()
	loop, _, conv := skillsLoopFixture(t, map[string]string{"document-create": "document_create"})

	desc := loadSkillDescription(t, loop)
	if !strings.Contains(desc, "document-create") {
		t.Fatalf("load_skill does not list the skill: %q", desc)
	}
	out, mutating, err := loop.dispatchForConversation(ctx, conv, "load_skill", []byte(`{"skill_id":"document-create"}`))
	if err != nil || mutating {
		t.Fatalf("load_skill: %s %v %v", out, mutating, err)
	}
	if !strings.Contains(out, "core rules text") || !strings.Contains(out, `"skill_id":"document-create"`) {
		t.Fatalf("load_skill reply lacks the core text or id: %s", out)
	}
}

// TestInternalSkillUnknownID checks an unbound skill_id fails cleanly instead
// of loading anything.
func TestInternalSkillUnknownID(t *testing.T) {
	ctx := context.Background()
	loop, _, conv := skillsLoopFixture(t, map[string]string{"document-create": "document_create"})
	out, _, err := loop.dispatchForConversation(ctx, conv, "load_skill", []byte(`{"skill_id":"nope"}`))
	if err == nil {
		t.Fatalf("unknown skill loaded: %s", out)
	}
}

// TestWithSkillsIgnoresNonInternalTools checks entries that do not name a known
// internal tool are dropped: with only such entries load_skill is not offered
// at all, and alongside a valid entry the bad ID is absent from the list.
func TestWithSkillsIgnoresNonInternalTools(t *testing.T) {
	ctx := context.Background()

	// Only non-internal tools: nothing valid remains, so load_skill stays off.
	loop, _, conv := skillsLoopFixture(t, map[string]string{"evil": "evil_external_tool", "self": "load_skill"})
	if loop.skills != nil || loop.skillTools != nil {
		t.Fatalf("invalid-only map enabled skills: %v %v", loop.skills, loop.skillTools)
	}
	if desc := loadSkillDescription(t, loop); desc != "" {
		t.Fatalf("load_skill offered without a valid binding: %q", desc)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conv, "load_skill", []byte(`{"skill_id":"evil"}`)); err == nil {
		t.Fatal("load_skill ran without a valid binding")
	}

	// A valid entry next to invalid ones: the valid ID is listed and loads,
	// the invalid ones are absent and refused.
	loop, _, conv = skillsLoopFixture(t, map[string]string{
		"document-create": "document_create",
		"evil":            "evil_external_tool",
		"self":            "load_skill",
	})
	desc := loadSkillDescription(t, loop)
	if !strings.Contains(desc, "document-create") || strings.Contains(desc, "evil") || strings.Contains(desc, "self") {
		t.Fatalf("load_skill description wrong: %q", desc)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conv, "load_skill", []byte(`{"skill_id":"evil"}`)); err == nil {
		t.Fatal("non-internal-tool skill loaded")
	}
	out, _, err := loop.dispatchForConversation(ctx, conv, "load_skill", []byte(`{"skill_id":"document-create"}`))
	if err != nil || !strings.Contains(out, "core rules text") {
		t.Fatalf("valid skill did not load: %s %v", out, err)
	}
}
