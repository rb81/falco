// This file serves the task inspection API (worker list, state, logs, stop,
// guidance), stored results (info, chunks, search) and the overall status.
// All reads go through the orchestrator Gateway so the UI sees exactly what
// the orchestrator sees, already bounded and redacted.
package web

import (
	"context"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/appconfig"
	"falco/internal/memory"
	"falco/internal/results"
	"falco/internal/workers"
)

// idPattern matches worker and result identifiers (hex or short tokens).
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// maxGuidanceBytes bounds one guidance message.
const maxGuidanceBytes = 4096

// taskRoutes registers the task and result endpoints.
func (s *Server) taskRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/workers", s.listWorkers)
	m.HandleFunc("GET /api/workers/{id}", s.getWorker)
	m.HandleFunc("GET /api/workers/{id}/logs", s.getLogs)
	m.HandleFunc("POST /api/workers/{id}/stop", s.stopWorker)
	m.HandleFunc("POST /api/workers/{id}/guidance", s.guideWorker)
	m.HandleFunc("POST /api/workers/{id}/resume", s.resumeWorker)
	m.HandleFunc("GET /api/results/search", s.searchResults)
	m.HandleFunc("GET /api/results/{id}", s.getResult)
	m.HandleFunc("GET /api/results/{id}/chunks", s.getChunks)
}

// ts formats a time for the browser.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// workerID validates the path id.
func (s *Server) workerID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		s.fail(w, http.StatusNotFound, "not found")
		return "", false
	}
	return id, true
}

// workerErr maps worker store errors to replies.
func (s *Server) workerErr(w http.ResponseWriter, err error) {
	if errors.Is(err, workers.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	s.fail(w, http.StatusInternalServerError, "could not read the task")
}

// chatNameSQL is the name shown for a chat (alias c): its title, or else the
// start of its first message.
const chatNameSQL = `COALESCE(NULLIF(c.title, ''), (SELECT substr(t.content, 1, 80) FROM conversation_turns t
	WHERE t.conversation_id = c.id AND t.kind = 'user' AND t.name = '' ORDER BY t.id LIMIT 1), '')`

// taskGroups maps the status filter of the Tasks page to the statuses it covers.
var taskGroups = map[string][]string{
	"active":  {"queued", "running"},
	"done":    {"completed"},
	"problem": {"failed", "limit_reached", "stopped"},
}

// likeText turns words typed by the user into a LIKE pattern that matches them
// literally, so % and _ typed by the user are not wildcards.
func likeText(text string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(text) + "%"
}

// listWorkers lists tasks, newest first, with the number and chat each one
// belongs to. Optional q finds tasks by words in the chat name or the brief, or
// by number ("#12"); optional status is one of active, done or problem. The
// brief is cut short because it can be very long. The list is paged: limit (at
// most 50) and offset choose the page, and "more" says whether another follows.
func (s *Server) listWorkers(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	group := r.URL.Query().Get("status")
	statuses, known := taskGroups[group]
	if len(query) > 100 || !utf8.ValidString(query) || (group != "" && !known) {
		s.fail(w, http.StatusBadRequest, "invalid search or filter")
		return
	}
	where, args := []string{"1 = 1"}, []any{}
	if query != "" {
		match := "(w.goal LIKE ? ESCAPE '\\' OR " + chatNameSQL + " LIKE ? ESCAPE '\\'"
		args = append(args, likeText(query), likeText(query))
		if n, err := strconv.ParseInt(strings.TrimPrefix(query, "#"), 10, 64); err == nil {
			match += " OR w.queue_order = ?"
			args = append(args, n)
		}
		where = append(where, match+")")
	}
	if known {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",")
		where = append(where, "w.status IN ("+marks+")")
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	var total int
	if err := s.d.DB.QueryRowContext(r.Context(), `SELECT COUNT(*)
		FROM workers w LEFT JOIN worker_origins o ON o.worker_id = w.id LEFT JOIN conversations c ON c.id = o.conversation_id
		WHERE `+strings.Join(where, " AND "), args...).Scan(&total); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list tasks")
		return
	}
	limit := intParam(r, "limit", 50, 1, 50)
	// One extra row tells whether another page exists.
	args = append(args, limit+1, intParam(r, "offset", 0, 0, 1<<20))
	rows, err := s.d.DB.QueryContext(r.Context(), `SELECT w.queue_order, w.id, w.status, w.stop_requested, w.created_at, w.updated_at,
		COALESCE(o.conversation_id, ''), `+chatNameSQL+`, substr(w.goal, 1, 140)
		FROM workers w LEFT JOIN worker_origins o ON o.worker_id = w.id LEFT JOIN conversations c ON c.id = o.conversation_id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY w.queue_order DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list tasks")
		return
	}
	defer rows.Close()
	type row struct {
		Number        int64  `json:"number"`
		ID            string `json:"id"`
		Status        string `json:"status"`
		StopRequested bool   `json:"stop_requested"`
		Created       string `json:"created_at"`
		Updated       string `json:"updated_at"`
		ChatID        string `json:"chat_id"`
		ChatTitle     string `json:"chat_title"`
		Brief         string `json:"brief"`
	}
	out := []row{}
	for rows.Next() {
		var x row
		var stop int
		var created, updated string
		if err := rows.Scan(&x.Number, &x.ID, &x.Status, &stop, &created, &updated, &x.ChatID, &x.ChatTitle, &x.Brief); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not list tasks")
			return
		}
		x.StopRequested, x.Created, x.Updated = stop != 0, created, updated
		x.ChatTitle, x.Brief = s.redact(x.ChatTitle), s.redact(x.Brief)
		out = append(out, x)
	}
	if rows.Err() != nil {
		s.fail(w, http.StatusInternalServerError, "could not list tasks")
		return
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	s.json(w, http.StatusOK, map[string]any{"workers": out, "more": more, "total": total})
}

// taskMeta finds a task's number and the chat it belongs to.
func (s *Server) taskMeta(ctx context.Context, id string) (number int64, chatID, chatTitle string) {
	_ = s.d.DB.QueryRowContext(ctx, `SELECT w.queue_order, COALESCE(o.conversation_id, ''), `+chatNameSQL+`
		FROM workers w LEFT JOIN worker_origins o ON o.worker_id = w.id LEFT JOIN conversations c ON c.id = o.conversation_id
		WHERE w.id = ?`, id).Scan(&number, &chatID, &chatTitle)
	return number, chatID, s.redact(chatTitle)
}

// resultJSON describes a stored result without its text.
type resultJSON struct {
	ID         string `json:"id"`
	TaskID     string `json:"task_id"`
	Tool       string `json:"tool"`
	Created    string `json:"created_at"`
	Bytes      int    `json:"bytes"`
	ChunkCount int    `json:"chunk_count"`
	Incomplete bool   `json:"incomplete"`
	Truncated  bool   `json:"truncated"`
}

// toResult converts result metadata.
func toResult(r results.Result) resultJSON {
	return resultJSON{r.ID, r.TaskID, r.Tool, ts(r.CreatedAt), r.Bytes, r.ChunkCount, r.Incomplete, r.Truncated}
}

// getWorker returns a worker's state, lifecycle events and result summary.
func (s *Server) getWorker(w http.ResponseWriter, r *http.Request) {
	id, ok := s.workerID(w, r)
	if !ok {
		return
	}
	v, err := s.d.Gateway.Inspect(r.Context(), id)
	if err != nil {
		s.workerErr(w, err)
		return
	}
	type event struct {
		At     string `json:"at"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	events := make([]event, 0, len(v.Events))
	for _, e := range v.Events {
		events = append(events, event{ts(e.CreatedAt), string(e.Status), s.redact(e.Detail)})
	}
	number, chatID, chatTitle := s.taskMeta(r.Context(), id)
	// Resolve the display model name: a preset name resolves to its model,
	// and an empty name (generic worker) resolves to the worker role's model.
	displayModel := v.Worker.Definition.Model
	if displayModel == "" {
		if role, err := s.d.Config.GetRole(r.Context(), appconfig.RoleWorker); err == nil {
			displayModel = role.Model
		}
	} else if wm, err := s.d.Config.ResolveWorkerModel(r.Context(), displayModel); err == nil {
		displayModel = wm.Model
	}
	out := map[string]any{
		"number": number, "chat_id": chatID, "chat_title": chatTitle,
		"instructions": s.redact(v.Worker.Definition.Instructions),
		"id":           v.Worker.ID, "goal": s.redact(v.Worker.Definition.Goal), "model": displayModel,
		"status": string(v.Worker.Status), "reason": string(v.Worker.Reason), "stop_requested": v.Worker.StopRequested,
		"max_tool_calls": v.Worker.Definition.MaxToolCalls, "max_seconds": v.Worker.Definition.MaxSeconds,
		"summary": s.redact(v.Worker.Summary), "result_id": v.Worker.ResultID,
		"created_at": ts(v.Worker.CreatedAt), "updated_at": ts(v.Worker.UpdatedAt),
		"events": events, "events_more": v.EventsMore,
	}
	if wm, err := s.d.Config.ResolveWorkerModel(r.Context(), v.Worker.Definition.Model); err == nil && wm.Mode == appconfig.ModeOneShot {
		out["one_shot"] = true
	}
	if v.Result != nil {
		res := map[string]any{"info": toResult(v.Result.Info), "hint": v.Result.RetrievalHint}
		if v.Result.Inline != nil {
			res["inline"] = s.redact(*v.Result.Inline)
		}
		out["result"] = res
	}
	list := []artifactJSON{}
	if s.d.Artifacts != nil {
		if metas, err := s.d.Artifacts.ForWorker(r.Context(), id); err == nil {
			for _, m := range metas {
				list = append(list, s.toArtifactJSON(m))
			}
		}
	}
	out["artifacts"] = list
	s.json(w, http.StatusOK, out)
}

// getLogs returns a page of a worker's call log.
func (s *Server) getLogs(w http.ResponseWriter, r *http.Request) {
	id, ok := s.workerID(w, r)
	if !ok {
		return
	}
	page, err := s.d.Gateway.Logs(r.Context(), id, int64(intParam(r, "after", 0, 0, 1<<30)), intParam(r, "limit", 50, 1, 50))
	if err != nil {
		s.workerErr(w, err)
		return
	}
	type entry struct {
		ID        int64  `json:"id"`
		At        string `json:"at"`
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Detail    string `json:"detail"`
		Truncated bool   `json:"truncated"`
	}
	entries := make([]entry, 0, len(page.Entries))
	for _, e := range page.Entries {
		entries = append(entries, entry{e.ID, ts(e.CreatedAt), string(e.Kind), s.redact(e.Name), s.redact(e.Detail), e.DetailTruncated})
	}
	s.json(w, http.StatusOK, map[string]any{"status": string(page.Status), "entries": entries, "next_after": page.NextAfterID, "more": page.More})
}

// taskMissing reports whether no task has this id. Stop and guidance report an
// unknown task and an inactive one with the same error, so the handlers look
// the task up to answer "not found" for the first and "conflict" for the second.
func (s *Server) taskMissing(ctx context.Context, id string) bool {
	_, err := s.d.Gateway.Inspect(ctx, id)
	return errors.Is(err, workers.ErrNotFound)
}

// stopWorker asks a worker to stop.
func (s *Server) stopWorker(w http.ResponseWriter, r *http.Request) {
	id, ok := s.workerID(w, r)
	if !ok {
		return
	}
	if err := s.d.Gateway.Stop(r.Context(), id); err != nil {
		if s.taskMissing(r.Context(), id) {
			s.fail(w, http.StatusNotFound, "not found")
		} else {
			s.fail(w, http.StatusConflict, "the task cannot be stopped (it may have finished)")
		}
		return
	}
	s.json(w, http.StatusAccepted, map[string]bool{"stop_requested": true})
}

// guideWorker queues guidance. The worker reads it at its next step; a model
// request already in flight is not changed.
func (s *Server) guideWorker(w http.ResponseWriter, r *http.Request) {
	id, ok := s.workerID(w, r)
	if !ok {
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	text, good := cleanText(in.Text, maxGuidanceBytes)
	if !good {
		s.fail(w, http.StatusBadRequest, "write guidance of up to 4096 bytes")
		return
	}
	if _, err := s.d.Gateway.Guide(r.Context(), id, text); err != nil {
		if s.taskMissing(r.Context(), id) {
			s.fail(w, http.StatusNotFound, "not found")
		} else {
			s.fail(w, http.StatusConflict, "the task is not active")
		}
		return
	}
	s.json(w, http.StatusAccepted, map[string]bool{"queued": true})
}

// resumeWorker lets a task that hit a limit, or was interrupted, carry on with
// more room. The extra amounts are optional; the defaults are used when absent.
func (s *Server) resumeWorker(w http.ResponseWriter, r *http.Request) {
	id, ok := s.workerID(w, r)
	if !ok {
		return
	}
	var in struct {
		ExtraToolCalls int `json:"extra_tool_calls"`
		ExtraSeconds   int `json:"extra_seconds"`
	}
	if r.ContentLength != 0 && !s.readJSON(w, r, &in) {
		return
	}
	worker, err := s.d.Gateway.Resume(r.Context(), id, in.ExtraToolCalls, in.ExtraSeconds)
	switch {
	case err == nil:
		s.json(w, http.StatusAccepted, map[string]any{"status": worker.Status, "max_tool_calls": worker.Definition.MaxToolCalls, "max_seconds": worker.Definition.MaxSeconds})
	case errors.Is(err, workers.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, http.StatusConflict, "this task cannot carry on: it must have hit a limit and be below the maximum limits")
	}
}

// resultErr maps result store errors to replies.
func (s *Server) resultErr(w http.ResponseWriter, err error) {
	if errors.Is(err, results.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	s.fail(w, http.StatusInternalServerError, "could not read the result")
}

// getResult returns result metadata only.
func (s *Server) getResult(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	info, err := s.d.Gateway.ResultInfo(r.Context(), id)
	if err != nil {
		s.resultErr(w, err)
		return
	}
	s.json(w, http.StatusOK, toResult(info))
}

// getChunks returns a bounded page of result chunks. A large result is never
// returned whole.
func (s *Server) getChunks(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	page, err := s.d.Gateway.ReadResult(r.Context(), id, intParam(r, "start", 1, 1, 1<<20), intParam(r, "count", 3, 1, 10))
	if err != nil {
		s.resultErr(w, err)
		return
	}
	type chunk struct {
		Number int    `json:"number"`
		Text   string `json:"text"`
	}
	chunks := make([]chunk, 0, len(page.Chunks))
	for _, c := range page.Chunks {
		chunks = append(chunks, chunk{c.Number, s.redact(c.Text)})
	}
	s.json(w, http.StatusOK, map[string]any{"info": toResult(page.Info), "chunks": chunks, "next_chunk": page.NextChunk})
}

// searchResults finds result chunks by keyword.
func (s *Server) searchResults(w http.ResponseWriter, r *http.Request) {
	q, ok := cleanText(r.URL.Query().Get("q"), 200)
	if !ok {
		s.fail(w, http.StatusBadRequest, "enter a search term of up to 200 bytes")
		return
	}
	page, err := s.d.Gateway.SearchResults(r.Context(), q, intParam(r, "offset", 0, 0, math.MaxInt), intParam(r, "limit", 10, 1, 20))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "the search could not run; try simpler words")
		return
	}
	type hit struct {
		ResultID  string `json:"result_id"`
		Chunk     int    `json:"chunk"`
		Excerpt   string `json:"excerpt"`
		Truncated bool   `json:"truncated"`
	}
	hits := make([]hit, 0, len(page.Hits))
	for _, h := range page.Hits {
		hits = append(hits, hit{h.ResultID, h.ChunkNumber, s.redact(h.Excerpt), h.ExcerptTruncated})
	}
	s.json(w, http.StatusOK, map[string]any{"hits": hits, "more": page.More, "next_offset": page.NextOffset})
}

// status summarises workers, stored results and the configured roles.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	counts := map[string]int{}
	rows, err := s.d.DB.QueryContext(r.Context(), `SELECT status, count(*) FROM workers GROUP BY status`)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read status")
		return
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not read status")
			return
		}
		counts[st] = n
	}
	if rows.Err() != nil {
		s.fail(w, http.StatusInternalServerError, "could not read status")
		return
	}
	active, byChat := s.activeTasks(r.Context())
	var resCount, resBytes int64
	_ = s.d.DB.QueryRowContext(r.Context(), `SELECT count(*), COALESCE(sum(bytes), 0) FROM results`).Scan(&resCount, &resBytes)
	var held, quarantined int
	_ = s.d.DB.QueryRowContext(r.Context(), `SELECT COALESCE(sum(status = 'held'), 0), COALESCE(sum(status = 'quarantined'), 0) FROM channel_messages WHERE status IN ('held', 'quarantined')`).Scan(&held, &quarantined)
	contactChanges, _ := s.d.Channel.Records().Contacts.CountPendingChanges(r.Context())
	libraryDeletes := 0
	if s.d.Library != nil {
		libraryDeletes, _ = s.d.Library.CountPendingDeletes(r.Context())
	}
	calendarInvites := 0
	if held, err := s.d.Calendar.Held(r.Context()); err == nil {
		calendarInvites = len(held)
	}
	memoryPending := 0
	if s.d.Memory != nil {
		if counts, err := s.d.Memory.Counts(r.Context()); err == nil {
			memoryPending = counts[memory.Pending]
		}
	}
	readingRequests := 0
	if s.d.Reading != nil {
		if list, err := s.d.Reading.PendingRequests(r.Context()); err == nil {
			readingRequests = len(list)
		}
	}
	_, orchErr := s.d.Config.GetRole(r.Context(), appconfig.RoleOrchestrator)
	_, workerErr := s.d.Config.GetRole(r.Context(), appconfig.RoleWorker)
	s.json(w, http.StatusOK, map[string]any{
		"workers": counts, "active_tasks": active, "active_by_chat": byChat, "review": map[string]int{"held": held, "quarantined": quarantined, "contact_changes": contactChanges, "library_deletes": libraryDeletes, "calendar_invites": calendarInvites, "memory_pending": memoryPending, "reading_requests": readingRequests}, "results": map[string]int64{"count": resCount, "bytes": resBytes},
		"orchestrator_configured": orchErr == nil, "worker_configured": workerErr == nil,
		// started identifies this process; the UI watches it across a restart.
		"started": s.started.UTC().Format(time.RFC3339),
	})
}

// activeTasks counts tasks that are waiting or running, in total and per chat.
// The page uses it to show that background work is going on.
func (s *Server) activeTasks(ctx context.Context) (total int, byChat map[string]int) {
	byChat = map[string]int{}
	rows, err := s.d.DB.QueryContext(ctx, `SELECT COALESCE(o.conversation_id, ''), count(*)
		FROM workers w LEFT JOIN worker_origins o ON o.worker_id = w.id
		WHERE w.status IN ('queued', 'running') GROUP BY 1`)
	if err != nil {
		return 0, byChat
	}
	defer rows.Close()
	for rows.Next() {
		var chat string
		var n int
		if rows.Scan(&chat, &n) == nil {
			total += n
			if chat != "" {
				byChat[chat] = n
			}
		}
	}
	return total, byChat
}
