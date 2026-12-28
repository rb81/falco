// This file runs the message_user tool: the one message the agent may send to
// the user per run. The tool opens a fresh chat in the global chat list holding
// the message and records the working chat it came from as the new chat's
// origin. It is listed only in Back Office working chats, and a second call in
// the same run is refused with a non-mutating usage error, so the loop feeds
// the refusal back to the model as feedback instead of ending the run as an
// uncertain mutation. See docs/orchestrator.md.
package orchestrator

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

// maxUserMessageBytes bounds the one message the agent may send to the user,
// like the bounds on other agent-written text.
const maxUserMessageBytes = 16000

// ErrMessageUserUnavailable means the handler refused delivery before writing
// because the origin is no longer a Back Office working chat.
var ErrMessageUserUnavailable = errors.New("invalid operation: message_user works only in a Back Office working chat")

// runStateKey carries the per-run state in the run context.
type runStateKey struct{}

// runState holds what one run has already done. It lives in the run context,
// not on the loop, because the loop serves many runs at once.
type runState struct {
	// messagedUser is true once this run sent its one message to the user.
	messagedUser bool
}

// messageUserTool sends the agent's one message to the user for this run. The
// first call mutates (it opens the user chat); every refusal is non-mutating
// and worded as a usage error the loop can feed back to the model.
func (l *Loop) messageUserTool(ctx context.Context, conversationID, text string) (any, bool, error) {
	state, _ := ctx.Value(runStateKey{}).(*runState)
	if state == nil || conversationID == "" {
		return nil, false, errors.New("invalid operation: message_user needs a running chat")
	}
	if state.messagedUser {
		// Non-mutating on purpose: nothing was written, so the loop reports
		// this as feedback and the run goes on instead of aborting as an
		// uncertain mutation.
		return nil, false, errors.New("invalid operation: you already sent your one message to the user this run; a second message is not possible")
	}
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || len(text) > maxUserMessageBytes {
		return nil, false, errors.New("invalid message: give one non-empty message of at most 16000 bytes")
	}
	if strings.TrimSpace(text) == NoReply {
		return nil, false, errors.New("invalid message: NO_REPLY is a quiet answer, not a message to send")
	}
	if l.messageUser == nil {
		return nil, false, errors.New("invalid operation: message_user is not enabled")
	}
	if !l.inBackOffice(ctx, conversationID) {
		return nil, false, ErrMessageUserUnavailable
	}
	// The handler opens the user chat and records this chat as its origin. If
	// it fails, the chat may exist, so the call counts as mutating and the
	// loop treats the outcome as uncertain.
	chatID, err := l.messageUser(ctx, conversationID, text)
	if errors.Is(err, ErrMessageUserUnavailable) {
		return nil, false, ErrMessageUserUnavailable
	}
	if err != nil {
		return nil, true, err
	}
	state.messagedUser = true
	return map[string]any{
		"chat_id": chatID,
		"note":    "The message now waits for the user in a fresh chat of the global chat list, recorded as coming from this working chat. You cannot send another message this run.",
	}, true, nil
}

// inBackOffice reports whether the conversation sits in the system-owned Back
// Office workspace, the only place the message_user tool may be used. In a
// normal user chat the agent answers directly and needs no such tool.
func (l *Loop) inBackOffice(ctx context.Context, conversationID string) bool {
	workspaceID, err := l.workspaces.WorkspaceOf(ctx, conversationID)
	if err != nil || workspaceID == "" {
		return false
	}
	system, err := l.workspaces.System(ctx)
	if err != nil {
		return false
	}
	return workspaceID == system.ID
}
