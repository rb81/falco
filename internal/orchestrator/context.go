// This file builds bounded model context without changing durable conversation history.
package orchestrator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"falco/internal/ctxprune"
	"fmt"
	"io"
	"strconv"
	"strings"

	"falco/internal/toolcallid"
)

// contextReader lets context assembly use the same snapshot as inbox delivery.
type contextReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// contextMessages builds the model's view from durable turns.
func (l *Loop) contextMessages(ctx context.Context, id string) ([]ConversationMessage, error) {
	return l.contextMessagesWithBudget(ctx, id, l.config.MaxContextBytes, 0)
}

// contextMessagesWithBudget reserves space for non-transcript model context.
func (l *Loop) contextMessagesWithBudget(ctx context.Context, id string, budget, fixedBytes int) ([]ConversationMessage, error) {
	return l.contextMessagesFromBudget(ctx, l.db, id, budget, fixedBytes)
}

// maxRawContext bounds how much stored history is read into memory before
// pruning. Stored history may be larger than the model budget: pruning and
// summaries bring it down, and only the final result must fit the budget.
const maxRawContext = 8 << 20

// contextMessagesFromBudget builds the pruned model context. It may call the
// summarizer, so it must not run inside a database transaction (the database
// has one connection). The pruned result must fit the budget and message limit.
func (l *Loop) contextMessagesFromBudget(ctx context.Context, db contextReader, id string, budget, fixedBytes int) ([]ConversationMessage, error) {
	messages, err := l.assembleContext(ctx, db, id, budget, fixedBytes)
	if err != nil {
		return nil, err
	}
	pruned, err := l.sharedPrune(ctx, id, messages, fixedBytes)
	if err != nil {
		return nil, err
	}
	return pruned, fitsBudget(pruned, budget, l.config.MaxMessages)
}

// admitContext is the check made while a turn is stored inside a transaction.
// It never summarizes. When a summarizer is configured, a history that is only
// too large is accepted, because the model-call step will summarize it. Without
// one, it must already fit.
func (l *Loop) admitContext(ctx context.Context, db contextReader, id string, budget, fixedBytes int) error {
	messages, err := l.assembleContext(ctx, db, id, budget, fixedBytes)
	if err != nil {
		return err
	}
	if l.summarizer != nil && l.summaries != nil {
		return nil
	}
	pruned, err := l.sharedPrune(ctx, id, messages, fixedBytes)
	if err != nil {
		return err
	}
	return fitsBudget(pruned, budget, l.config.MaxMessages)
}

// fitsBudget checks the final, pruned context against the byte and message limits.
func fitsBudget(messages []ConversationMessage, budget, maxMessages int) error {
	var size int
	for _, m := range messages {
		size += len(m.Name) + len(m.Content) + len(m.ToolCallID)
	}
	if size > budget || len(messages) > maxMessages {
		return fmt.Errorf("%w: conversation context cannot be reclaimed", ErrLoopLimit)
	}
	return nil
}

// horizonNote replaces the turns that are older than the context horizon. It
// has no counts in it, so it stays identical between model calls.
const horizonNote = "Earlier turns of this conversation are stored but not shown here. " +
	"Use search to find details from them."

// contextHorizon returns the id of the oldest stored turn the model may be
// shown, or 0 when the whole conversation fits. A long-running conversation
// keeps every turn in the database, but only its newest part is loaded, so it
// never becomes too long to continue. The start moves in steps of half the
// message limit, so the beginning of the context (and any provider prompt
// cache built on it) stays the same for many turns in a row.
func (l *Loop) contextHorizon(ctx context.Context, db contextReader, id string) (int64, error) {
	var count int
	var size int64
	err := db.QueryRowContext(ctx, `SELECT count(*),
		COALESCE(sum(length(CAST(content AS BLOB)) + length(CAST(name AS BLOB))), 0)
		FROM conversation_turns WHERE conversation_id = ?`, id).Scan(&count, &size)
	if err != nil {
		return 0, fmt.Errorf("measure conversation: %w", err)
	}
	limit := min(l.config.MaxMessages, maxLoopMessages)
	if count <= limit && size <= maxRawContext {
		return 0, nil
	}
	var cutoff int64
	if count > limit {
		step := max(limit/2, 1)
		skip := (count - step) / step * step
		if err := db.QueryRowContext(ctx, `SELECT id FROM conversation_turns WHERE conversation_id = ?
			ORDER BY id LIMIT 1 OFFSET ?`, id, skip).Scan(&cutoff); err != nil {
			return 0, fmt.Errorf("find context horizon: %w", err)
		}
	}
	var keptBytes int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(length(CAST(content AS BLOB)) + length(CAST(name AS BLOB))), 0)
		FROM conversation_turns WHERE conversation_id = ? AND id >= ?`, id, cutoff).Scan(&keptBytes); err != nil {
		return 0, fmt.Errorf("measure context horizon: %w", err)
	}
	if keptBytes > maxRawContext {
		// Keep the newest turns that fit in half the raw limit.
		err := db.QueryRowContext(ctx, `SELECT min(id) FROM (
			SELECT id, sum(length(CAST(content AS BLOB)) + length(CAST(name AS BLOB)))
				OVER (ORDER BY id DESC) AS running
			FROM conversation_turns WHERE conversation_id = ? AND id >= ?) WHERE running <= ?`,
			id, cutoff, maxRawContext/2).Scan(&cutoff)
		if err != nil {
			return 0, fmt.Errorf("find context horizon: %w", err)
		}
	}
	// A result whose call is cut off cannot be shown, so start after it.
	var kind string
	if err := db.QueryRowContext(ctx, `SELECT kind FROM conversation_turns WHERE id = ?`, cutoff).Scan(&kind); err != nil {
		return 0, fmt.Errorf("find context horizon: %w", err)
	}
	if kind == "tool" {
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(min(id), ?) FROM conversation_turns
			WHERE conversation_id = ? AND id > ?`, cutoff+1, id, cutoff).Scan(&cutoff); err != nil {
			return 0, fmt.Errorf("find context horizon: %w", err)
		}
	}
	return cutoff, nil
}

// assembleContext reads the stored turns, checks their pairing and replaces
// old reloadable results by short placeholders. It does not summarize. Turns
// older than the context horizon are left out and replaced by one note.
func (l *Loop) assembleContext(ctx context.Context, db contextReader, id string, budget, fixedBytes int) ([]ConversationMessage, error) {
	cutoff, err := l.contextHorizon(ctx, db, id)
	if err != nil {
		return nil, err
	}
	var count int
	var size int64
	err = db.QueryRowContext(ctx, `SELECT count(*),
		COALESCE(sum(length(CAST(content AS BLOB)) + length(CAST(name AS BLOB))), 0)
		FROM conversation_turns WHERE conversation_id = ? AND id >= ?`, id, cutoff).Scan(&count, &size)
	if err != nil {
		return nil, fmt.Errorf("measure conversation: %w", err)
	}
	effectiveCallIDs, _, err := conversationCallIDs(ctx, db, id)
	if err != nil {
		return nil, err
	}
	for turnID, callID := range effectiveCallIDs {
		if turnID >= cutoff {
			size += int64(len(callID))
		}
	}
	replacements := make(map[int64]string)
	trigger := int64(l.config.MaxContextBytes*l.config.PruneTriggerPercent/100 - fixedBytes)
	target := int64(l.config.MaxContextBytes*l.config.PruneTargetPercent/100 - fixedBytes)
	if trigger < 0 {
		trigger = 0
	}
	if target < 0 {
		target = 0
	}
	if size > trigger {
		// Results before the latest user turn, or older than the newest eight turns, may become short reload hints.
		var replacementBytes int
		after := max(cutoff-1, 0)
		for {
			var turnID int64
			var name, content, arguments string
			err := db.QueryRowContext(ctx, prunableResultsQuery, id, after, maxReadOutput, maxLoopArgument).
				Scan(&turnID, &name, &content, &arguments)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("find reloadable result: %w", err)
			}
			after = turnID
			placeholder, ok := resultPlaceholder(name, arguments, content)
			if !ok || len(placeholder) >= len(content) {
				continue
			}
			available, err := resultStillAvailable(ctx, db, name, content)
			if err != nil {
				return nil, fmt.Errorf("check stored result: %w", err)
			}
			if !available {
				continue
			}
			replacementBytes += len(placeholder)
			if replacementBytes > maxRawContext {
				return nil, fmt.Errorf("%w: conversation context", ErrLoopLimit)
			}
			replacements[turnID] = placeholder
			size -= int64(len(content) - len(placeholder))
			if size <= target {
				break
			}
		}
	}
	if size > maxRawContext {
		return nil, fmt.Errorf("%w: conversation context cannot be reclaimed", ErrLoopLimit)
	}
	rows, err := db.QueryContext(ctx, `SELECT id,
		CASE WHEN name IN ('worker_completion', 'event') AND inbox_id IS NOT NULL THEN name ELSE kind END,
		CASE WHEN length(CAST(content AS BLOB)) <= ? THEN content ELSE '' END,
		CASE WHEN length(CAST(name AS BLOB)) <= ? THEN name ELSE '' END,
		COALESCE(inbox_id, 0), length(CAST(content AS BLOB)), length(CAST(name AS BLOB))
		FROM conversation_turns WHERE conversation_id = ? AND id >= ? ORDER BY id LIMIT ?`,
		maxReadOutput, maxLoopArgument, id, cutoff, maxLoopMessages+1)
	if err != nil {
		return nil, fmt.Errorf("read conversation: %w", err)
	}
	defer rows.Close()
	messages := make([]ConversationMessage, 0, count+1)
	var actualSize int
	if cutoff > 0 {
		messages = append(messages, ConversationMessage{Kind: "review", Content: horizonNote})
		actualSize += len(horizonNote)
	}
	for rows.Next() {
		var m ConversationMessage
		var contentBytes, nameBytes int
		if err := rows.Scan(&m.ID, &m.Kind, &m.Content, &m.Name, &m.InboxID, &contentBytes, &nameBytes); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		if contentBytes > maxReadOutput || nameBytes > maxLoopArgument {
			return nil, fmt.Errorf("%w: oversized conversation turn", ErrLoopLimit)
		}
		m.ToolCallID = effectiveCallIDs[m.ID]
		if replacement, ok := replacements[m.ID]; ok {
			m.Content = replacement
		}
		actualSize += len(m.Name) + len(m.Content) + len(m.ToolCallID)
		if actualSize > maxRawContext || len(messages) >= maxLoopMessages {
			return nil, fmt.Errorf("%w: conversation context", ErrLoopLimit)
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate conversation: %w", err)
	}
	return messages, nil
}

// sharedPrune applies the shared, model-aware pruning steps (skill reload
// placeholders, old call arguments and the optional stored summary) when the
// estimated tokens pass the configured trigger. Messages keep their order and
// call/result pairing; only content is replaced or a prefix becomes a summary.
func (l *Loop) sharedPrune(ctx context.Context, conversationID string, messages []ConversationMessage, fixedBytes int) ([]ConversationMessage, error) {
	window := l.config.ContextWindowTokens
	if window == 0 {
		window = ctxprune.TokensForBytes(l.config.MaxContextBytes)
	}
	// The byte budget is a hard limit too, so the window never exceeds it.
	if byBytes := ctxprune.TokensForBytes(l.config.MaxContextBytes); window > byBytes {
		window = byBytes
	}
	window -= ctxprune.TokensForBytes(fixedBytes)
	if window < 1 {
		return nil, fmt.Errorf("%w: conversation context", ErrLoopLimit)
	}
	cfg := ctxprune.Config{
		Policy:     ctxprune.Policy{WindowTokens: window, TriggerPercent: l.config.PruneTriggerPercent, TargetPercent: l.config.PruneTargetPercent},
		Summarizer: l.summarizer, Store: l.summaries, Scope: "conversation:" + conversationID,
	}
	// A trailing call still waiting for its result stays as it is.
	var pending []ConversationMessage
	if n := len(messages); n > 0 && messages[n-1].Kind == "call" {
		messages, pending = messages[:n-1], messages[n-1:]
	}
	neutral, byRef := toNeutral(messages)
	result, err := ctxprune.Prune(ctx, neutral, cfg)
	if errors.Is(err, ctxprune.ErrTooLarge) && l.config.ContextWindowTokens > 0 {
		return nil, fmt.Errorf("%w: conversation context cannot be reclaimed", ErrLoopLimit)
	}
	// With a derived window the byte budget, already enforced above, is the hard limit.
	if err != nil && !errors.Is(err, ctxprune.ErrTooLarge) {
		return nil, fmt.Errorf("prune conversation context: %w", err)
	}
	return append(fromNeutral(result.Messages, byRef), pending...), nil
}

// turnRef names a stored conversation turn for summary source references.
func turnRef(id int64) string { return fmt.Sprintf("turn:%d", id) }

// toNeutral converts conversation messages to the shared pruning form.
// load_skill results get a reload hint taken from their paired call.
func toNeutral(messages []ConversationMessage) ([]ctxprune.Message, map[string]ConversationMessage) {
	byRef := make(map[string]ConversationMessage, len(messages))
	out := make([]ctxprune.Message, 0, len(messages))
	var callArgs string
	for _, m := range messages {
		ref := turnRef(m.ID)
		byRef[ref] = m
		switch m.Kind {
		case "call":
			callArgs = m.Content
			out = append(out, ctxprune.Message{Ref: ref, Role: ctxprune.Assistant,
				ToolCalls: []ctxprune.ToolCall{{ID: m.ToolCallID, Name: m.Name, Arguments: m.Content}}})
		case "tool":
			var args struct {
				SkillID string `json:"skill_id"`
			}
			reload := ""
			if m.Name == ctxprune.LoadSkillTool && json.Unmarshal([]byte(callArgs), &args) == nil && args.SkillID != "" {
				reload = fmt.Sprintf("call load_skill again with skill_id %q", args.SkillID)
			}
			out = append(out, ctxprune.Message{Ref: ref, Role: ctxprune.Tool, ToolCallID: m.ToolCallID,
				ToolName: m.Name, Content: m.Content, Reload: reload})
		case "assistant":
			out = append(out, ctxprune.Message{Ref: ref, Role: ctxprune.Assistant, Content: m.Content})
		default:
			out = append(out, ctxprune.Message{Ref: ref, Role: ctxprune.User, Content: m.Content})
		}
	}
	return out, byRef
}

// fromNeutral maps pruned messages back onto the original conversation messages.
// A stored summary becomes one "review" message, the codec's text-only user kind.
func fromNeutral(pruned []ctxprune.Message, byRef map[string]ConversationMessage) []ConversationMessage {
	out := make([]ConversationMessage, 0, len(pruned))
	for _, p := range pruned {
		if p.Summary {
			out = append(out, ConversationMessage{Kind: "review", Content: p.Content})
			continue
		}
		m := byRef[p.Ref]
		switch m.Kind {
		case "call":
			m.Content = p.ToolCalls[0].Arguments
		case "tool", "assistant", "user", "worker_completion", "event", "review":
			m.Content = p.Content
		}
		out = append(out, m)
	}
	return out
}

// conversationCallIDs resolves legacy IDs consistently and rejects ambiguous stored pairs.
func conversationCallIDs(ctx context.Context, db contextReader, conversationID string) (map[int64]string, map[string]struct{}, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, kind, name, tool_call_id FROM conversation_turns
		WHERE conversation_id = ? ORDER BY id`, conversationID)
	if err != nil {
		return nil, nil, fmt.Errorf("read conversation call IDs: %w", err)
	}
	defer rows.Close()
	type turnIDRow struct {
		id     int64
		kind   string
		name   string
		callID string
	}
	var turns []turnIDRow
	used := make(map[string]struct{})
	for rows.Next() {
		var turn turnIDRow
		if err := rows.Scan(&turn.id, &turn.kind, &turn.name, &turn.callID); err != nil {
			return nil, nil, fmt.Errorf("scan conversation call IDs: %w", err)
		}
		if turn.kind == "call" && turn.callID != "" {
			if !toolcallid.Valid(turn.callID) {
				return nil, nil, fmt.Errorf("%w: conversation contains an invalid tool-call ID", ErrLoopLimit)
			}
			if _, exists := used[turn.callID]; exists {
				return nil, nil, toolcallid.ErrCollision
			}
			used[turn.callID] = struct{}{}
		}
		turns = append(turns, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate conversation call IDs: %w", err)
	}
	resolved := make(map[int64]string)
	pendingID, pendingTool := "", ""
	for _, turn := range turns {
		switch turn.kind {
		case "call":
			if pendingID != "" {
				return nil, nil, fmt.Errorf("%w: conversation has adjacent calls without a result", ErrLoopLimit)
			}
			callID := turn.callID
			if callID == "" {
				callID = toolcallid.UniqueConversationFallback(turn.id, used)
				used[callID] = struct{}{}
			}
			resolved[turn.id] = callID
			pendingID, pendingTool = callID, turn.name
		case "tool":
			if pendingID == "" || turn.name != pendingTool ||
				(turn.callID != "" && (!toolcallid.Valid(turn.callID) || turn.callID != pendingID)) {
				return nil, nil, fmt.Errorf("%w: conversation result does not match its call", ErrLoopLimit)
			}
			resolved[turn.id] = pendingID
			pendingID, pendingTool = "", ""
		default:
			if pendingID != "" || turn.callID != "" {
				return nil, nil, fmt.Errorf("%w: conversation call has no adjacent result", ErrLoopLimit)
			}
		}
	}
	return resolved, used, nil
}

// prunableResultsQuery selects one older, paired result at a time to bound memory.
const prunableResultsQuery = `
SELECT t.id, t.name, t.content, c.content
FROM conversation_turns t
JOIN conversation_turns c ON c.id = (SELECT max(p.id) FROM conversation_turns p
 WHERE p.conversation_id = t.conversation_id AND p.id < t.id)
WHERE t.conversation_id = ? AND t.id > ? AND t.kind = 'tool' AND c.kind = 'call' AND c.name = t.name
 AND t.name IN ('read_result', 'inspect', 'search', 'search_results') -- search_results: retired tool, still in older chats
 AND t.id < max(
  COALESCE((SELECT max(u.id) FROM conversation_turns u WHERE u.conversation_id = t.conversation_id AND u.kind = 'user'),
   (SELECT max(last.id) FROM conversation_turns last WHERE last.conversation_id = t.conversation_id)),
  COALESCE((SELECT min(r.id) FROM (SELECT id FROM conversation_turns
   WHERE conversation_id = t.conversation_id ORDER BY id DESC LIMIT 8) r), 0))
 AND length(CAST(t.content AS BLOB)) <= ? AND length(CAST(c.content AS BLOB)) <= ?
ORDER BY t.id LIMIT 1`

// resultStillAvailable checks the original content against the shared result store.
func resultStillAvailable(ctx context.Context, db contextReader, name, content string) (bool, error) {
	switch name {
	case "read_result":
		var page ChunkPage
		if !decodeStored(content, &page) {
			return false, nil
		}
		var infoMatches bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM results WHERE id = ?
			AND bytes = ? AND chunk_count = ? AND incomplete = ? AND truncated = ?)`,
			page.Info.ID, page.Info.Bytes, page.Info.ChunkCount, page.Info.Incomplete, page.Info.Truncated).Scan(&infoMatches)
		if err != nil || !infoMatches {
			return false, err
		}
		for _, chunk := range page.Chunks {
			var matches bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM content_chunks c JOIN content_items i ON i.id = c.item_id
				WHERE i.kind = 'result' AND i.ref = ? AND c.number = ? AND c.text = ?)`, chunk.ResultID, chunk.Number, chunk.Text).Scan(&matches)
			if err != nil || !matches {
				return false, err
			}
		}
		return true, nil
	case "inspect":
		var view WorkerView
		if !decodeStored(content, &view) || view.Result == nil || view.Result.Inline == nil {
			return false, nil
		}
		info := view.Result.Info
		var matches bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM results r WHERE r.id = ?
			AND r.task_id = ? AND r.bytes = ? AND r.chunk_count = ? AND r.incomplete = ? AND r.truncated = ?
			AND ((r.chunk_count = 0 AND ? = '') OR (r.chunk_count = 1 AND EXISTS
				(SELECT 1 FROM content_chunks c JOIN content_items i ON i.id = c.item_id
					WHERE i.kind = 'result' AND i.ref = r.id AND c.number = 1 AND c.text = ?))))`,
			info.ID, info.TaskID, info.Bytes, info.ChunkCount, info.Incomplete, info.Truncated,
			*view.Result.Inline, *view.Result.Inline).Scan(&matches)
		return matches, err
	case "search":
		var out SearchOutput
		if !decodeStored(content, &out) {
			return false, nil
		}
		reloadable := 0
		for _, hit := range out.Hits {
			if !reloadableHit(hit) {
				continue
			}
			reloadable++
			ok, err := searchHitStillStored(ctx, db, hit)
			if err != nil || !ok {
				return false, err
			}
		}
		return reloadable > 0, nil
	case "search_results":
		var page SearchPage
		if !decodeStored(content, &page) {
			return false, nil
		}
		for _, hit := range page.Hits {
			var text string
			err := db.QueryRowContext(ctx, `SELECT c.text FROM content_chunks c JOIN content_items i ON i.id = c.item_id
				WHERE i.kind = 'result' AND i.ref = ? AND c.number = ? AND length(CAST(c.text AS BLOB)) <= ?`,
				hit.ResultID, hit.ChunkNumber, maxReadBytes).Scan(&text)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if !strings.HasPrefix(text, hit.Excerpt) {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

// reloadableHit says whether a search hit's text can be read again later from
// something stored here: result store items, library files and chat turns.
// Mail and plugin records are not pruned: their access can change, so their
// short excerpts stay in the transcript.
func reloadableHit(h SearchAreaHit) bool {
	switch h.Area {
	case areaResearch, areaAttachments, areaLibrary, areaThisChat, areaAllChats:
		return true
	}
	return false
}

// reloadHint tells the model how to read a pruned hit again.
func reloadHint(area string) string {
	switch area {
	case areaLibrary:
		return "use read_library with id and number."
	case areaThisChat, areaAllChats:
		return "use read_chat with chat_id and id."
	}
	return "use read_result with id and number."
}

// searchHitStillStored checks the stored text still begins with, or for a chat
// turn still contains, the excerpt the model saw, so a pruned hit is never
// pointed at text that changed or is gone.
func searchHitStillStored(ctx context.Context, db contextReader, h SearchAreaHit) (bool, error) {
	switch h.Area {
	case areaThisChat, areaAllChats:
		turn, err := strconv.ParseInt(h.ID, 10, 64)
		if err != nil || h.ChatID == "" {
			return false, nil
		}
		query := `SELECT EXISTS(SELECT 1 FROM conversation_turns WHERE id = ? AND conversation_id = ?`
		args := []any{turn, h.ChatID}
		parts := 0
		for _, part := range strings.Split(h.Excerpt, "...") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			query += ` AND instr(CAST(content AS BLOB), CAST(? AS BLOB)) > 0`
			args = append(args, part)
			parts++
		}
		if parts == 0 {
			return false, nil
		}
		var found bool
		err = db.QueryRowContext(ctx, query+`)`, args...).Scan(&found)
		if err != nil {
			return false, err
		}
		return found, nil
	}
	kind := "result"
	if h.Area == areaLibrary {
		kind = "library"
	}
	var text string
	err := db.QueryRowContext(ctx, `SELECT c.text FROM content_chunks c JOIN content_items i ON i.id = c.item_id
		WHERE i.kind = ? AND i.ref = ? AND c.number = ? AND length(CAST(c.text AS BLOB)) <= ?`,
		kind, h.ID, h.Number, maxReadBytes).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && strings.HasPrefix(text, h.Excerpt), err
}

// resultPlaceholder retains retrieval information only for recognized complete shapes.
func resultPlaceholder(name, arguments, content string) (string, bool) {
	switch name {
	case "read_result":
		var args struct {
			ResultID string `json:"result_id"`
			Start    int    `json:"start"`
			Count    int    `json:"count"`
		}
		var page ChunkPage
		if !decodeStored(arguments, &args) || !decodeStored(content, &page) ||
			args.ResultID == "" || args.ResultID != page.Info.ID ||
			args.Start < 1 || args.Count < 1 || args.Count > maxReadChunks ||
			len(page.Chunks) == 0 || len(page.Chunks) > args.Count {
			return "", false
		}
		for i, chunk := range page.Chunks {
			if chunk.ResultID != args.ResultID || chunk.Number != args.Start+i || chunk.Number > page.Info.ChunkCount {
				return "", false
			}
		}
		next := args.Start + len(page.Chunks)
		if next > page.Info.ChunkCount {
			next = 0
		}
		if page.NextChunk != next {
			return "", false
		}
		placeholder := struct {
			Pruned       bool   `json:"pruned"`
			ResultID     string `json:"result_id"`
			Bytes        int    `json:"bytes"`
			ChunkCount   int    `json:"chunk_count"`
			Incomplete   bool   `json:"incomplete"`
			Truncated    bool   `json:"truncated"`
			Start        int    `json:"start"`
			Count        int    `json:"count"`
			NextChunk    int    `json:"next_chunk"`
			Instructions string `json:"instructions"`
		}{true, args.ResultID, page.Info.Bytes, page.Info.ChunkCount, page.Info.Incomplete,
			page.Info.Truncated, args.Start, len(page.Chunks), page.NextChunk,
			"Text omitted from context; reload this page with read_result using result_id, start and count."}
		return encodePlaceholder(placeholder)
	case "inspect":
		var args struct {
			WorkerID string `json:"worker_id"`
		}
		var view WorkerView
		if !decodeStored(arguments, &args) || !decodeStored(content, &view) ||
			view.Result == nil || view.Result.Inline == nil || args.WorkerID == "" ||
			view.Worker.ID != args.WorkerID || view.Result.Info.ID == "" ||
			view.Result.Info.TaskID != args.WorkerID || view.Result.Info.ChunkCount > 1 {
			return "", false
		}
		view.Result.Inline = nil
		view.Result.RetrievalHint = "Inline text omitted from context; reload it with read_result using Info.ID, start 1 and count 1."
		return encodePlaceholder(view)
	case "search":
		var args struct {
			Query  string   `json:"query"`
			Areas  []string `json:"areas"`
			Mode   string   `json:"mode"`
			Offset int      `json:"offset"`
			Limit  int      `json:"limit"`
		}
		var out SearchOutput
		if !decodeStored(arguments, &args) || !decodeStored(content, &out) ||
			args.Query == "" || args.Offset < 0 || args.Limit < 1 || args.Limit > maxSearchHits || len(out.Hits) > args.Limit {
			return "", false
		}
		reloadable := 0
		for i := range out.Hits {
			if !reloadableHit(out.Hits[i]) {
				continue
			}
			if out.Hits[i].ID == "" {
				return "", false
			}
			reloadable++
			out.Hits[i].Excerpt = "Excerpt omitted from context; " + reloadHint(out.Hits[i].Area)
			out.Hits[i].ExcerptTruncated = true
		}
		if reloadable == 0 {
			return "", false
		}
		return encodePlaceholder(out)
	case "search_results":
		var args struct {
			Query  string `json:"query"`
			Mode   string `json:"mode"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		var page SearchPage
		if !decodeStored(arguments, &args) || !decodeStored(content, &page) ||
			args.Query == "" || args.Offset < 0 || args.Limit < 1 || args.Limit > maxSearchHits ||
			len(page.Hits) == 0 || len(page.Hits) > args.Limit {
			return "", false
		}
		for i := range page.Hits {
			if page.Hits[i].ResultID == "" || page.Hits[i].ChunkNumber < 1 {
				return "", false
			}
			page.Hits[i].Excerpt = "Excerpt omitted from context; use read_result with ResultID and ChunkNumber."
			page.Hits[i].ExcerptTruncated = true
		}
		return encodePlaceholder(page)
	}
	return "", false
}

// decodeStored rejects malformed or unrecognized historical output structures.
func decodeStored(text string, target any) bool {
	decoder := json.NewDecoder(bytes.NewBufferString(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return false
	}
	return errors.Is(decoder.Decode(new(any)), io.EOF)
}

// encodePlaceholder converts a compact reload hint into a tool-result message.
func encodePlaceholder(value any) (string, bool) {
	encoded, err := json.Marshal(value)
	return string(encoded), err == nil
}
