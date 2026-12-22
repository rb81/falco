// This file defines the bundled core skills that the app seeds into the skills
// store at startup: short, always-on rules for the chat agent's own internal
// tools, bound to those tools with orchestrator.WithSkills (see live.go).
// Longer format and style guidance is not seeded here; it lives in the help
// center (internal/help) and the agent reads it on demand with read_help.
package app

import (
	"falco/internal/skills"
)

// documentCreateSkillID is the bundled skill that explains the document_create
// internal tool to the chat agent. buildLoop binds this ID to the tool.
const documentCreateSkillID = "document-create"

// CoreSkills returns the bundled core skills seeded at startup. The text is
// trusted application content, never user, model, plugin or network input, so
// keep it short and point at the help center for long guidance.
func CoreSkills() []skills.CoreSkill {
	return []skills.CoreSkill{{
		ID:      documentCreateSkillID,
		Version: "1",
		Text: `Rules for document_create, always on:
- Never invent or pad content: turn the user's material into the document, and say what is missing instead of filling gaps.
- A refusal is feedback, not a failure: fix the named field or input and call again. Nothing is written on a refusal.
- Formula cells need output "xlsx"; in any other output they are refused.
- theme is only "default" or "plain".
- When a source is converted to a non-text format, the editable source sidecar is saved automatically next to the result; do not create it yourself.
- In your reply, put the returned ref:file marker alone on its own line, with one short sentence naming the format and any loss (fidelity, projection, warnings).
- Long format and style guidance lives in the help center: search area "help" for help/tools-document-create and help/style-pdf, help/style-docx, help/style-pptx or help/style-xlsx, and read a hit with read_help.`,
	}}
}
