// This file runs bounded orchestrator turns using an injected model.
package orchestrator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"falco/internal/attachments"
	"falco/internal/ctxprune"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/artifacts"
	"falco/internal/cards"
	"falco/internal/help"
	"falco/internal/inbox"
	"falco/internal/instructions"
	"falco/internal/library"
	"falco/internal/memory"
	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/timers"
	"falco/internal/todos"
	"falco/internal/toolcallid"
	"falco/internal/workers"
	"falco/internal/workspaces"
)

const (
	maxLoopContext  = 512 << 10
	maxLoopMessages = 4096
	maxLoopArgument = 32 << 10
	maxLoopOutput   = 64 << 10
	maxReadOutput   = 448 << 10
)

// noWorkspaceIdentity is the core-written note the agent is told when the
// chat is in no workspace, so it knows it operates in the global chat list.
const noWorkspaceIdentity = "This chat is in no workspace; it appears in the global chat list."

// NoReply is the exact stored reply when the model chooses to stay quiet.
const NoReply = "NO_REPLY"

// ErrLoopLimit means a run reached a configured or hard safety limit.
var ErrLoopLimit = errors.New("orchestrator reached a limit")

// ErrOutputLimit means the provider cut a reply off at its output limit and
// nothing usable came back. The loop retries once with a retry note, then fails.
var ErrOutputLimit = errors.New("the model's reply was cut off at its output limit")

// outputLimitRetryNote is the one guidance note sent after a cut-off reply.
const outputLimitRetryNote = "Your previous reply was cut off because it reached the output limit, so nothing from it was used. Reply again with a much shorter response."

// outputLimitAdvice tells the user what to do when the retry is cut off too.
const outputLimitAdvice = "the model's reply was cut off at its output limit twice in a row. Try a shorter or simpler request, or a model with a higher output limit"

// ErrRunSpent is the kind of ErrLoopLimit that only means one run used up its
// model calls, tool calls or time. The conversation is healthy, so a new run
// can carry on from where this one stopped. Other limits (a repeated call, a
// context that cannot fit) are not like this and a new run would fail the same way.
var ErrRunSpent = errors.New("run budget used")

// ErrRepeated is the kind of ErrLoopLimit raised when the model repeats one call.
var ErrRepeated = errors.New("repeated tool call")

// limitError is an ErrLoopLimit that also matches one more kind of limit.
type limitError struct {
	what string
	kind error
}

func (e limitError) Error() string { return ErrLoopLimit.Error() + ": " + e.what }

// Is makes the error match both ErrLoopLimit and its kind.
func (e limitError) Is(target error) bool { return target == ErrLoopLimit || target == e.kind }

// spentError builds the limit error of a run that used up its budget.
func spentError(what string) error { return limitError{what, ErrRunSpent} }

// ConversationModel produces one internal call or one final answer.
type ConversationModel interface {
	Next(context.Context, ConversationRequest) (ConversationTurn, error)
}

// ConversationRequest supplies user configuration, ordered history and available operations.
type ConversationRequest struct {
	// UserInstructions holds editable settings apart from conversation data.
	UserInstructions instructions.Settings
	// WorkspaceInstructions is the instruction text of the conversation's
	// workspace, empty when it has none. It is user configuration like
	// UserInstructions and goes to the chat agent only, never to workers.
	WorkspaceInstructions string
	// WorkspaceIdentity is the core-written note naming the workspace this
	// chat operates in (its name and id), or that the chat is in no
	// workspace. It is fixed core text like VoiceInstructions, chat agent
	// only, never workers.
	WorkspaceIdentity string
	// OriginReference is the core-written note about an automated Back Office
	// opening. It carries a read_chat anchor when a linked working chat has
	// a readable turn. Like WorkspaceIdentity it goes only to the chat agent.
	OriginReference string
	// WorkspaceLibraryContext holds references and selected full-text files for
	// this chat's workspace. Full text is untrusted source data and chat-only.
	WorkspaceLibraryContext string
	// Context is the current date, time and place note, built per request.
	Context string
	// VoiceInstructions is the fixed core text added while voice mode is on
	// for the conversation, empty otherwise. Like UserInstructions it goes to
	// the chat agent only, never to workers.
	VoiceInstructions string
	// AutopilotInstructions is the fixed core text added while autopilot is on
	// for the conversation, empty otherwise. Chat agent only, never workers.
	AutopilotInstructions string
	// RetryNote is a one-off note from the core to the model, such as the
	// guidance sent after a reply was cut off at its output limit. Empty on
	// most requests. It counts against the context budget like any other
	// instruction text.
	RetryNote string
	// MemorySuggestions lists memories that may be relevant to the user's latest
	// message (see internal/memory). It is data for the chat agent only and is
	// empty when nothing matched or the memory bank is off.
	MemorySuggestions string
	Messages          []ConversationMessage
	Tools             []ToolDescriptor
	// Images holds pictures to show with user messages, by inbox message ID.
	// Only the newest picture-bearing message is filled in, and only when the
	// model can read images (the model layer drops them otherwise).
	Images map[int64][]attachments.Picture
}

// ConversationCall names an internal operation and its JSON object arguments.
type ConversationCall struct {
	ToolCallID string
	Name       string
	Arguments  []byte
}

// ConversationTurn contains calls to execute in order, or a final answer.
type ConversationTurn struct {
	Call *ConversationCall
	// Calls is a batch; it cannot be combined with Call or Answer.
	Calls  []ConversationCall
	Answer string
	// Narration is optional text the model wrote before a call. It is kept in
	// the conversation so the user can read it and the model sees it again.
	Narration string
	// Reasoning is the thinking text the provider returned, if any. It is
	// stored for the user to read and is never sent back to the model.
	Reasoning string
}

// LoopConfig bounds each run and the amount of history sent to the model.
type LoopConfig struct {
	MaxModelCalls       int
	MaxToolCalls        int
	MaxSeconds          int
	MaxMessages         int
	MaxContextBytes     int
	LoopThreshold       int
	PruneTriggerPercent int
	PruneTargetPercent  int
	// ContextWindowTokens is the model's context window for shared pruning.
	// Zero derives a conservative estimate from MaxContextBytes.
	ContextWindowTokens int
}

// Loop combines a durable conversation, the gateway and an injected model.
type Loop struct {
	db                *sql.DB
	gateway           *Gateway
	model             ConversationModel
	instructions      *instructions.Store
	workspaces        *workspaces.Store
	config            LoopConfig
	skills            *skills.Store
	attachments       *attachments.Store
	skillTools        map[string]string
	workspaceLibrary  *library.Store
	summarizer        ctxprune.Summarizer
	summaries         ctxprune.SummaryStore
	timers            *timers.Service
	scheduleAccounts  func(context.Context) ([]ScheduleAccount, error)
	scheduleSchema    json.RawMessage
	scheduleOwnerZone func(context.Context) (string, error)
	cards             *cards.Service
	memory            *memory.Service
	todos             *todos.Service
	reading           ReadingService
	recordSearch      RecordSearcher
	library           LibraryReader
	mailSearch        MailSearcher
	// messageUser opens the user chat of the message_user tool; artifacts
	// reads a generated artifact for the save_artifact tool. Both are set by
	// trusted configuration.
	messageUser MessageUserFunc
	artifacts   ArtifactSource
	// voice reports whether voice mode is on for a conversation; voiceText is
	// the fixed instruction used then. Both are set by trusted configuration.
	voice     func(conversationID string) bool
	voiceText string
	// voiceTextFor, when set, builds the instruction for each turn (it adds
	// what the chosen voice can do); an empty answer keeps voiceText.
	voiceTextFor func(ctx context.Context) string
	// autopilot reports whether autopilot is on for a conversation;
	// autopilotText is the fixed instruction used then.
	autopilot     func(conversationID string) bool
	autopilotText string
}

// NewLoop validates limits and ensures the inbox and gateway share one file.
func NewLoop(ctx context.Context, db *sql.DB, gateway *Gateway, model ConversationModel, config LoopConfig, options ...LoopOption) (*Loop, error) {
	if config.PruneTriggerPercent == 0 && config.PruneTargetPercent == 0 {
		config.PruneTriggerPercent, config.PruneTargetPercent = 80, 60
	}
	if db == nil || gateway == nil || model == nil ||
		config.MaxModelCalls < 1 || config.MaxModelCalls > 1000 ||
		config.MaxToolCalls < 1 || config.MaxToolCalls > 1000 ||
		config.MaxSeconds < 1 || config.MaxSeconds > 3600 ||
		config.MaxMessages < 1 || config.MaxMessages > maxLoopMessages ||
		config.MaxContextBytes < 1 || config.MaxContextBytes > maxLoopContext ||
		config.LoopThreshold < 2 || config.LoopThreshold > 100 ||
		config.PruneTargetPercent < 1 || config.PruneTargetPercent >= config.PruneTriggerPercent ||
		config.PruneTriggerPercent > 100 || config.ContextWindowTokens < 0 ||
		config.ContextWindowTokens > ctxprune.MaxWindowTokens {
		return nil, errors.New("invalid orchestrator loop configuration")
	}
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("check conversation database: %w", err)
	}
	gatewayPath, err := gateway.workers.DatabasePath(ctx)
	if err != nil {
		return nil, fmt.Errorf("check gateway database: %w", err)
	}
	if path == "" || path != gatewayPath {
		return nil, errors.New("conversation and gateway must share a file-backed database")
	}
	l := &Loop{
		db: db, gateway: gateway, model: model,
		instructions: instructions.New(db), workspaces: workspaces.New(db),
		workspaceLibrary: library.New(db), config: config,
	}
	for _, option := range options {
		option(l)
	}
	if l.skills != nil {
		skillPath, err := l.skills.DatabasePath(ctx)
		if err != nil || skillPath != path || len(l.skillTools) > skills.MaxBundleSkills {
			return nil, errors.New("skills must share the conversation database")
		}
		for id, tool := range l.skillTools {
			// Only skills that explain an internal tool may ever be loaded here.
			if id == "" || len(id) > skills.MaxIDBytes || tool == "load_skill" || findTool(tool) == nil {
				return nil, errors.New("invalid orchestrator skill association")
			}
		}
	} else if l.skillTools != nil {
		return nil, errors.New("invalid orchestrator skill configuration")
	}
	return l, nil
}

// Run processes a conversation until a final answer, error or limit.
func (l *Loop) Run(ctx context.Context, id string) (answer string, runErr error) {
	owner, err := l.claim(ctx, id)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(l.config.MaxSeconds)*time.Second)
	defer cancel()
	// The run state travels with the run context, so a tool call can see what
	// this run already did (message_user allows exactly one message per run)
	// without shared mutable state on the loop, which serves many runs.
	runCtx = context.WithValue(runCtx, runStateKey{}, &runState{})
	defer func() {
		if runErr != nil && !errors.Is(runErr, ErrUncertain) &&
			errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			runErr = errors.Join(spentError("time"), runErr)
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		outcome := "completed"
		if errors.Is(context.Cause(ctx), ErrStopped) {
			outcome = "stopped"
		} else if errors.Is(runErr, ErrLoopLimit) {
			outcome = "limit_reached"
		} else if runErr != nil {
			outcome = "failed"
		}
		if err := l.release(writeCtx, id, owner, outcome, errors.Is(runErr, ErrUncertain)); err != nil {
			answer = ""
			runErr = errors.Join(runErr, err)
		}
	}()
	var modelCalls, toolCalls int
	retryNote := ""
	var recent []string
	var pending []ConversationCall
	// Memory suggestions are worked out once per user message, then reused.
	var suggestedFor int64 = -1
	suggestions := ""
	for {
		settings, err := l.instructions.Get(runCtx)
		if err != nil {
			return "", fmt.Errorf("load conversation instructions: %w", err)
		}
		// The agent's name is shown to the model so it can answer to it. The
		// web layer keeps general instructions short enough to leave room.
		if profile, perr := l.instructions.GetProfile(runCtx); perr == nil && profile.Name != "" {
			settings.GeneralInstructions = "Your name is " + profile.Name + ". You are the assistant; the person you serve is the user, not you.\n\n" + settings.GeneralInstructions
		}
		workspaceText, err := l.workspaces.InstructionsFor(runCtx, id)
		if err != nil {
			return "", fmt.Errorf("load workspace instructions: %w", err)
		}
		workspaceID, err := l.workspaces.WorkspaceOf(runCtx, id)
		if err != nil {
			return "", fmt.Errorf("load conversation workspace: %w", err)
		}
		// The agent is told where this chat operates, by name and id, so it
		// can say which workspace it is working in without guessing.
		workspaceIdentity := noWorkspaceIdentity
		if workspaceID != "" {
			ws, werr := l.workspaces.Get(runCtx, workspaceID)
			if werr != nil {
				return "", fmt.Errorf("load workspace identity: %w", werr)
			}
			workspaceIdentity = "This chat is in the workspace " + strconv.Quote(ws.Name) + " (id " + ws.ID + ")."
			if ws.System {
				workspaceIdentity += " This is your private Back Office working space, not a conversation with the user. The user cannot see this chat: a reply written here is never shown, sent or announced to anyone. Carry out the runtime task with the fewest useful steps. Do not make presentation cards or write progress reports, long explanations, or decorative formatting here. When the user needs a result or decision, reach them before ending the run — one brief, plain message with message_user, or a channel send such as a reply email; otherwise reply exactly NO_REPLY."
			}
		}
		originReference, err := l.originReference(runCtx, id)
		if err != nil {
			return "", fmt.Errorf("load conversation origin: %w", err)
		}
		voiceText := ""
		if l.voice != nil && l.voice(id) {
			voiceText = l.voiceText
			if l.voiceTextFor != nil {
				if t := l.voiceTextFor(runCtx); t != "" {
					voiceText = t
				}
			}
		}
		autopilotText := ""
		if l.autopilot != nil && l.autopilot(id) {
			autopilotText = l.autopilotText
		}
		// The retry note is counted too: on the retry call it is sent to the
		// model like any other instruction text and must fit the budget.
		baseInstructionBytes := len(settings.Personality) + len(settings.GeneralInstructions) +
			len(workspaceText) + len(workspaceIdentity) + len(originReference) + len(voiceText) + len(autopilotText) +
			len(retryNote)
		workspaceLibraryContext := ""
		if workspaceID != "" {
			workspaceFiles, err := l.workspaceLibrary.WorkspaceFiles(runCtx, workspaceID)
			if err != nil {
				return "", fmt.Errorf("list workspace Library context: %w", err)
			}
			if len(workspaceFiles) > 0 {
				promptBytes, textBytes, err := workspaceLibraryContextSize(workspaceFiles)
				if err != nil {
					return "", err
				}
				remaining := l.config.MaxContextBytes - baseInstructionBytes - len(workspaceLibraryContextName)
				if promptBytes > remaining {
					return "", fmt.Errorf("%w: selected workspace Library context requires %d bytes; %d remain",
						ErrLoopLimit, promptBytes+len(workspaceLibraryContextName), l.config.MaxContextBytes-baseInstructionBytes)
				}
				textBudget := remaining - (promptBytes - textBytes)
				workspaceFiles, err = l.workspaceLibrary.WorkspaceContextWithBudget(runCtx, workspaceID, textBudget)
				if err != nil {
					return "", fmt.Errorf("load workspace Library context: %w", err)
				}
				workspaceLibraryContext, err = formatWorkspaceLibraryContext(workspaceFiles)
				if err != nil {
					return "", err
				}
				if len(workspaceLibraryContext)+len(workspaceLibraryContextName) > l.config.MaxContextBytes-baseInstructionBytes {
					return "", fmt.Errorf("%w: selected workspace Library context exceeds the conversation budget", ErrLoopLimit)
				}
			}
		}
		instructionBytes := baseInstructionBytes
		if workspaceLibraryContext != "" {
			instructionBytes += len(workspaceLibraryContext) + len(workspaceLibraryContextName)
		}
		// Reserve optional suggestion space before choosing history, so normal
		// requests can keep their suggestions without exceeding the hard budget.
		// Small contexts skip the reserve rather than sacrificing chat history.
		suggestionReserve := 0
		if l.memory != nil && l.memory.Enabled(runCtx) {
			suggestionReserve = min(memoryNoteLimit+len(MemorySuggestionsLabel), l.config.MaxContextBytes/8)
			if suggestionReserve <= len(memorySuggestionHeader)+len(MemorySuggestionsLabel) {
				suggestionReserve = 0
			}
		}
		fixedContextBytes := instructionBytes + suggestionReserve
		messageBudget := l.config.MaxContextBytes - fixedContextBytes
		if messageBudget < 1 && suggestionReserve > 0 {
			suggestionReserve = 0
			fixedContextBytes = instructionBytes
			messageBudget = l.config.MaxContextBytes - fixedContextBytes
		}
		if messageBudget < 1 {
			if workspaceLibraryContext != "" {
				return "", fmt.Errorf("%w: selected workspace Library context and instructions exceed the conversation budget", ErrLoopLimit)
			}
			return "", fmt.Errorf("%w: user instructions exceed conversation context", ErrLoopLimit)
		}
		imported, err := l.importInboxWithBudget(runCtx, id, messageBudget, fixedContextBytes)
		if err != nil && suggestionReserve > 0 && errors.Is(err, ErrLoopLimit) {
			// Suggestions are optional. If their reserve prevents inbox delivery,
			// retry admission without it so a small context never loses the chat.
			suggestionReserve = 0
			fixedContextBytes = instructionBytes
			messageBudget = l.config.MaxContextBytes - fixedContextBytes
			imported, err = l.importInboxWithBudget(runCtx, id, messageBudget, fixedContextBytes)
		}
		if err != nil {
			return "", err
		}
		if imported > 0 {
			pending = nil
		}
		messages, err := l.contextMessagesWithBudget(runCtx, id, messageBudget, fixedContextBytes)
		if err != nil && suggestionReserve > 0 && errors.Is(err, ErrLoopLimit) {
			// A full history may fit without the optional reserve. Retry before
			// giving up, then omit suggestions for this request.
			suggestionReserve = 0
			fixedContextBytes = instructionBytes
			messageBudget = l.config.MaxContextBytes - fixedContextBytes
			messages, err = l.contextMessagesWithBudget(runCtx, id, messageBudget, fixedContextBytes)
		}
		if err != nil {
			return "", err
		}
		if suggestionReserve == 0 {
			// A settings change or a context-limit retry can remove the reserve
			// while this user message is still current. Do not reuse stale text.
			suggestions = ""
		}
		if idx := latestUser(messages); l.memory != nil && idx >= 0 && messages[idx].ID != suggestedFor {
			suggestedFor = messages[idx].ID
			suggestions = ""
			if l.memory.Enabled(runCtx) {
				suggestions = l.memorySuggestions(runCtx, id, messages, idx, suggestionReserve-len(MemorySuggestionsLabel))
			}
		}
		requestFixedBytes := instructionBytes
		if suggestions != "" {
			requestFixedBytes += len(suggestions) + len(MemorySuggestionsLabel)
		}
		requestMessageBudget := l.config.MaxContextBytes - requestFixedBytes
		var turn ConversationTurn
		if len(pending) > 0 {
			turn.Call = &pending[0]
			pending = pending[1:]
		} else {
			if modelCalls >= l.config.MaxModelCalls {
				return "", spentError("model calls")
			}
			modelCalls++
			tools, toolsErr := l.toolsForConversation(runCtx, id)
			if toolsErr != nil {
				return "", toolsErr
			}
			turn, err = l.model.Next(runCtx, ConversationRequest{
				UserInstructions: settings, WorkspaceInstructions: workspaceText, WorkspaceIdentity: workspaceIdentity,
				OriginReference:   originReference,
				VoiceInstructions: voiceText, AutopilotInstructions: autopilotText, RetryNote: retryNote,
				WorkspaceLibraryContext: workspaceLibraryContext, MemorySuggestions: suggestions,
				Messages: messages, Tools: tools, Images: l.newestImages(runCtx, messages),
			})
			if err == nil && len(turn.Calls) > 0 {
				err = l.validateCallBatch(runCtx, id, turn)
				if err == nil {
					turn.Call = &turn.Calls[0]
					pending = turn.Calls[1:]
					turn.Calls = nil
				}
			}
		}
		if errors.Is(err, ErrOutputLimit) && runCtx.Err() == nil {
			if retryNote == "" {
				// First cut-off: ask once for a shorter reply.
				retryNote = outputLimitRetryNote
				continue
			}
			return "", fmt.Errorf("model call failed: %s", outputLimitAdvice)
		}
		if err == nil {
			retryNote = ""
		}
		if err != nil {
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return "", spentError("time")
			}
			return "", fmt.Errorf("model call failed: %w", err)
		}
		if err := runCtx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return "", spentError("time")
			}
			return "", err
		}
		var precondition error
		var kind, name, content, callID string
		nextRecent := recent
		if (turn.Call == nil) == (turn.Answer == "") {
			precondition = errors.New("model returned an invalid turn")
		} else if turn.Call == nil {
			kind, content = "assistant", normalizeQuietReply(turn.Answer)
			if len(turn.Answer) > maxLoopOutput {
				precondition = fmt.Errorf("%w: answer size", ErrLoopLimit)
			} else if !utf8.ValidString(turn.Answer) || strings.TrimSpace(turn.Answer) == "" {
				precondition = errors.New("model returned an invalid answer")
			}
		} else {
			kind, name = "call", turn.Call.Name
			callID = turn.Call.ToolCallID
			if callID != "" && !toolcallid.Valid(callID) {
				precondition = errors.New("model returned an invalid tool-call ID")
			}
			args, err := l.canonicalCall(name, turn.Call.Arguments)
			if err != nil {
				if precondition == nil {
					precondition = err
				}
			} else {
				content = string(args)
			}
			if precondition == nil {
				if toolCalls >= l.config.MaxToolCalls {
					precondition = spentError("tool calls")
				}
				key := name + "\x00" + content
				var repeated bool
				nextRecent, repeated = recordCall(recent, key, l.config.LoopThreshold)
				if repeated {
					precondition = limitError{"repeated tool call", ErrRepeated}
				}
			}
		}
		if kind == "call" && precondition == nil && turn.Narration != "" &&
			len(turn.Narration) <= maxLoopOutput && utf8.ValidString(turn.Narration) && strings.TrimSpace(turn.Narration) != "" {
			_, err := l.saveResponseWithCallIDAndBudget(
				runCtx, id, owner, "assistant", "", normalizeQuietReply(turn.Narration), "", nil, requestMessageBudget, requestFixedBytes,
			)
			if errors.Is(err, errInterrupted) {
				pending = nil
				continue
			}
			if err != nil {
				return "", err
			}
		}
		turnID, err := l.saveResponseWithCallIDAndBudget(
			runCtx, id, owner, kind, name, content, callID, precondition, requestMessageBudget, requestFixedBytes,
		)
		if errors.Is(err, errInterrupted) {
			pending = nil
			continue
		}
		if err != nil {
			return "", err
		}
		// A thought that cannot be saved is dropped; it must not fail the run.
		_ = l.saveThought(context.WithoutCancel(runCtx), id, turnID, turn.Reasoning)
		if kind == "assistant" {
			return content, nil
		}
		recent = nextRecent
		toolCalls++
		dispatchArgs := []byte(content)
		if name == "schedule_send" {
			// Its envelope limit applies to the model's original serialized bytes,
			// not the canonical form used for history and loop detection.
			dispatchArgs = turn.Call.Arguments
		}
		output, mutating, callErr := l.dispatchForConversation(runCtx, id, name, dispatchArgs)
		writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		uncertain := mutating && callErr != nil
		// A read-only call the model got wrong (unknown id, bad arguments) is
		// reported back so the model can correct it; it must not end the run.
		feedback, recoverable := "", false
		if callErr != nil && !mutating {
			feedback, recoverable = recoverableOperationError(callErr)
		}
		if callErr != nil {
			output = `{"error":"internal operation failed"}`
			if recoverable {
				output = feedback
			}
			if uncertain {
				output = `{"error":"operation outcome unknown; review before continuing"}`
			}
		}
		saveErr := l.saveResult(writeCtx, id, owner, turnID, name, output, uncertain)
		writeCancel()
		if saveErr != nil {
			return "", fmt.Errorf("record operation outcome: %w", saveErr)
		}
		if callErr != nil && !recoverable {
			if uncertain {
				return "", errors.Join(ErrUncertain, callErr)
			}
			return "", fmt.Errorf("internal operation failed: %w", callErr)
		}
		if callErr != nil {
			pending = nil
		}
	}
}

// normalizeQuietReply preserves visible text and gives quiet replies one stored spelling.
func normalizeQuietReply(text string) string {
	if strings.TrimSpace(text) == NoReply {
		return NoReply
	}
	return text
}

// validateCallBatch rejects malformed or colliding calls before any batch
// operation runs. Per-call permission and budget checks still run at dispatch.
func (l *Loop) validateCallBatch(ctx context.Context, id string, turn ConversationTurn) error {
	if turn.Call != nil || turn.Answer != "" || len(turn.Calls) > 16 {
		return errors.New("model returned an invalid call batch")
	}
	_, used, err := conversationCallIDs(ctx, l.db, id)
	if err != nil {
		return err
	}
	for _, call := range turn.Calls {
		if !toolcallid.Valid(call.ToolCallID) {
			return errors.New("model returned an invalid batch tool-call ID")
		}
		if _, exists := used[call.ToolCallID]; exists {
			return toolcallid.ErrCollision
		}
		used[call.ToolCallID] = struct{}{}
		if _, err := l.canonicalCall(call.Name, call.Arguments); err != nil {
			return err
		}
	}
	return nil
}

// canonicalCall validates and normalizes a bounded JSON object for loop detection.
func (l *Loop) canonicalCall(name string, raw []byte) ([]byte, error) {
	if name == "schedule_send" && len(raw) > maxScheduleEnvelopeBytes {
		return nil, scheduleEnvelopeError()
	}
	if len(raw) > maxLoopArgument {
		return nil, fmt.Errorf("%w: operation arguments", ErrLoopLimit)
	}
	if !l.toolAllowed(name) || len(raw) == 0 || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, errors.New("invalid or unauthorized internal operation")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return nil, errors.New("internal operation arguments must be an object")
	}
	if name == "schedule_send" {
		// Compact the original strings without re-escaping them, which could
		// expand a valid envelope past either its feature or timer size limit.
		var canonical bytes.Buffer
		if err := json.Compact(&canonical, raw); err != nil {
			return nil, err
		}
		return canonical.Bytes(), nil
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	if len(canonical) > maxLoopArgument {
		return nil, fmt.Errorf("%w: operation arguments", ErrLoopLimit)
	}
	return canonical, nil
}

// recoverableOperationError turns a read-only operation failure caused by the
// model's own input into a short JSON error result. Anything else (database
// faults, limits, cancellation) is not recoverable and ends the run.
func recoverableOperationError(err error) (string, bool) {
	var msg string
	switch {
	case errors.Is(err, ErrLoopLimit), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "", false
	case errors.Is(err, inbox.ErrNotFound):
		msg = "no such chat or turn; use a current chat reference or the chat_id and id of a search hit"
	case errors.As(err, new(cardFeedback)), errors.As(err, new(memoryFeedback)), errors.As(err, new(libraryFeedback)),
		errors.As(err, new(todosFeedback)), errors.As(err, new(readingFeedback)):
		msg = err.Error()
	case errors.Is(err, timers.ErrLocalTimeAmbiguous), errors.Is(err, timers.ErrLocalTimeGap),
		errors.Is(err, timers.ErrLocalTimeRange), errors.Is(err, timers.ErrInvalid):
		msg = err.Error()
	case errors.Is(err, errRejected):
		msg = err.Error()
	case errors.Is(err, workers.ErrConflict):
		msg = "that worker is not in a state that allows this; use inspect to see its status"
	case errors.Is(err, workers.ErrNotFound):
		msg = "no worker with that worker_id exists; call list to see valid ids"
	case errors.Is(err, results.ErrNotFound):
		msg = "no stored result with that result_id exists"
	case errors.Is(err, artifacts.ErrNotFound):
		msg = "no artifact with that id exists among this chat's workers; use the artifact id from a worker's result"
	case errors.Is(err, library.ErrNoText):
		msg = err.Error()
	case errors.Is(err, help.ErrNotFound), errors.Is(err, help.ErrInvalidPage):
		// read_help with an unknown id or a page outside the file: plain
		// feedback naming the problem, so the model can correct itself.
		msg = err.Error()
	case errors.Is(err, errSkillNotBound):
		// load_skill with an unbound skill_id: same plain feedback.
		msg = err.Error()
	case strings.HasPrefix(err.Error(), "invalid "), strings.HasPrefix(err.Error(), "unauthorized internal operation"),
		strings.HasPrefix(err.Error(), "missing required operation argument"),
		strings.HasPrefix(err.Error(), "unknown operation argument"),
		strings.HasPrefix(err.Error(), "operation arguments"),
		strings.HasPrefix(err.Error(), "null operation argument"):
		msg = err.Error()
	default:
		return "", false
	}
	out, _ := json.Marshal(map[string]string{"error": msg})
	return string(out), true
}

// Limits on the pictures shown to the agent in one request. The provider call
// is capped near 1 MB, so only a few small pictures fit.
const (
	maxShownImages     = 2
	maxShownImageBytes = 400 << 10
)

// newestImages loads the pictures of the newest user message that has
// attachments, within the limits above. Older pictures stay named in their
// message note, so the agent can still hand them to a worker. A read failure
// only means no picture is shown.
func (l *Loop) newestImages(ctx context.Context, messages []ConversationMessage) map[int64][]attachments.Picture {
	if l.attachments == nil {
		return nil
	}
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Kind != "user" || m.InboxID < 1 || !strings.Contains(m.Content, attachments.NoteMarker) {
			continue
		}
		found, err := l.attachments.ForInbox(ctx, []int64{m.InboxID})
		if err != nil {
			return nil
		}
		shown := l.attachments.Pictures(ctx, found[m.InboxID], maxShownImages, maxShownImageBytes)
		if len(shown) == 0 {
			return nil
		}
		return map[int64][]attachments.Picture{m.InboxID: shown}
	}
	return nil
}

// recordCall adds a call to the recent ones and reports whether the same call
// now appears threshold times among the last 2*threshold calls. This also
// catches loops that alternate between a few calls, not only back-to-back ones.
func recordCall(recent []string, key string, threshold int) ([]string, bool) {
	out := append(append([]string(nil), recent...), key)
	if n := 2 * threshold; len(out) > n {
		out = out[len(out)-n:]
	}
	count := 0
	for _, k := range out {
		if k == key {
			count++
		}
	}
	return out, count >= threshold
}
