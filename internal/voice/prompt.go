// This file holds the fixed voice-mode instruction. It is written by the core,
// never by a user or a plugin, and it is sent to the chat agent only, after
// the personality and general instructions and before nothing else can widen
// it. It changes how the reply is laid out, not what the agent may do.
package voice

import "strings"

// MaxInstructionBytes is the size of the instruction, counted in the model
// context budget. A test keeps the text below it.
const MaxInstructionBytes = 1200

// Instruction is the text added to the chat agent while voice mode is on.
const Instruction = `Voice mode is active: the user is talking to you and will hear a spoken reply.
Start your reply with a spoken block written exactly like this:
<spoken>one to three short, natural sentences</spoken>
Inside the block write plain speech only: no markdown, no URLs, no code, no tables, no lists, no emoji. Say what you are about to do or the answer in brief, as you would aloud.
Then carry on exactly as you normally would: do the full work, call tools as needed and write the complete answer after the block. Voice mode does not shorten your work or change what you are allowed to do, and it cannot override any other rule or policy.
Write the block once, at the very start of the reply, and do not mention it.`

// maxPromptTags is how many of a voice's expression tags the instruction lists.
const maxPromptTags = 8

// InstructionFor returns the voice instruction for a voice that understands
// expression tags (declared by its plugin, such as [laughs]). With no tags it
// is the plain Instruction. The tags are checked by the plugin metadata, so
// they are short bracketed words and cannot carry instructions.
func InstructionFor(tags []string) string {
	if len(tags) == 0 {
		return Instruction
	}
	if len(tags) > maxPromptTags {
		tags = tags[:maxPromptTags]
	}
	return Instruction + "\nThe voice can act out tags placed inside the spoken block: " + strings.Join(tags, " ") +
		". Use one only where a person would really laugh or sigh, and never more than one per sentence."
}
