// This file builds the overview shown on the Usage page of the settings: what
// the agent itself and each worker used, as model calls, tokens and tool calls.
// Tool calls are counted from the records the conversation and the workers
// already keep, so nothing extra is stored.
package usage

import (
	"context"
	"fmt"
	"time"
)

// MaxOverviewWorkers bounds how many workers (newest first) an overview lists.
const MaxOverviewWorkers = 100

// Party is the use of one actor: the agent or a single worker.
type Party struct {
	Models    []ModelUse `json:"models"`
	ToolCalls int64      `json:"tool_calls"`
}

// WorkerUse is one worker's use with enough detail to recognise it.
type WorkerUse struct {
	ID     string `json:"id"`
	Goal   string `json:"goal"`
	Status string `json:"status"`
	Party
}

// Overview is the agent's own use plus that of the newest workers. WorkersTotal
// counts every worker that has used anything, including those not listed.
type Overview struct {
	Agent        Party       `json:"agent"`
	Workers      []WorkerUse `json:"workers"`
	WorkersTotal int         `json:"workers_total"`
}

// DayUse is one day's totals across the agent and every worker. Day is the UTC
// date (YYYY-MM-DD), matching the day buckets the usage chart shows.
type DayUse struct {
	Day    string `json:"day"`
	Calls  int64  `json:"calls"`
	Input  int64  `json:"input_tokens"`
	Output int64  `json:"output_tokens"`
}

// DailyWindow is the stretch of days the usage chart shows: the days with use
// inside it, oldest first, plus the window's first and last day so the caller
// can fill the quiet days and label the axis.
type DailyWindow struct {
	Start string   `json:"start"` // first day shown, YYYY-MM-DD; empty when there is no use
	End   string   `json:"end"`   // last day shown, YYYY-MM-DD; empty when there is no use
	Days  []DayUse `json:"days"`  // days with use inside the window, oldest first
}

// Daily returns the per-day totals for the chart window. The window ends at
// the newest day with use, not at today, so an installation that has not been
// used for weeks still shows its history instead of an empty chart. It starts
// at the first day recorded, but never reaches more than days back from the
// end; days <= 0 means 30. Days without a call are omitted; the caller fills
// the gaps.
func (s *Store) Daily(ctx context.Context, days int) (DailyWindow, error) {
	if days <= 0 {
		days = 30
	}
	// The newest days+1 active days are enough to place the window: more
	// active days than the cap means the span certainly exceeds it, and fewer
	// means the query returned the whole history, so the first day recorded is
	// known.
	rows, err := s.db.QueryContext(ctx, `SELECT substr(created_at, 1, 10) AS day, COUNT(*), SUM(input_tokens), SUM(output_tokens)
		FROM model_usage GROUP BY day ORDER BY day DESC LIMIT ?`, days+1)
	if err != nil {
		return DailyWindow{}, fmt.Errorf("read daily usage: %w", err)
	}
	defer rows.Close()
	newest := []DayUse{}
	for rows.Next() {
		var d DayUse
		if err := rows.Scan(&d.Day, &d.Calls, &d.Input, &d.Output); err != nil {
			return DailyWindow{}, fmt.Errorf("read daily usage: %w", err)
		}
		newest = append(newest, d)
	}
	if err := rows.Err(); err != nil {
		return DailyWindow{}, fmt.Errorf("read daily usage: %w", err)
	}
	out := DailyWindow{Days: []DayUse{}}
	if len(newest) == 0 {
		return out, nil
	}
	end := newest[0].Day
	start := addDays(end, -(days - 1))
	if len(newest) <= days && newest[len(newest)-1].Day > start {
		start = newest[len(newest)-1].Day
	}
	out.Start = start
	out.End = end
	for i := len(newest) - 1; i >= 0; i-- {
		if d := newest[i]; d.Day >= start {
			out.Days = append(out.Days, d)
		}
	}
	return out, nil
}

// addDays shifts a YYYY-MM-DD day by n days, returning it unchanged when it
// does not parse.
func addDays(day string, n int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

// Overview totals use for the agent (all conversations) and for each worker.
func (s *Store) Overview(ctx context.Context) (Overview, error) {
	out := Overview{Agent: Party{Models: []ModelUse{}}, Workers: []WorkerUse{}}
	rows, err := s.db.QueryContext(ctx, `SELECT worker_id, model, COUNT(*), SUM(input_tokens), SUM(output_tokens)
		FROM model_usage GROUP BY worker_id, model ORDER BY worker_id, model`)
	if err != nil {
		return out, fmt.Errorf("read usage overview: %w", err)
	}
	defer rows.Close()
	byWorker := map[string][]ModelUse{}
	for rows.Next() {
		var id string
		var m ModelUse
		if err := rows.Scan(&id, &m.Model, &m.Calls, &m.Input, &m.Output); err != nil {
			return out, fmt.Errorf("read usage overview: %w", err)
		}
		if id == "" {
			out.Agent.Models = append(out.Agent.Models, m)
		} else {
			byWorker[id] = append(byWorker[id], m)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read usage overview: %w", err)
	}
	// An agent tool call is a "call" turn; a worker's is a logged tool_call.
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_turns WHERE kind = 'call'`).Scan(&out.Agent.ToolCalls); err != nil {
		return out, fmt.Errorf("count agent tool calls: %w", err)
	}
	calls, err := s.workerToolCalls(ctx)
	if err != nil {
		return out, err
	}
	for id := range calls {
		if _, ok := byWorker[id]; !ok {
			byWorker[id] = []ModelUse{}
		}
	}
	out.WorkersTotal = len(byWorker)
	wr, err := s.db.QueryContext(ctx, `SELECT id, goal, status FROM workers ORDER BY queue_order DESC`)
	if err != nil {
		return out, fmt.Errorf("read usage workers: %w", err)
	}
	defer wr.Close()
	for wr.Next() && len(out.Workers) < MaxOverviewWorkers {
		var w WorkerUse
		if err := wr.Scan(&w.ID, &w.Goal, &w.Status); err != nil {
			return out, fmt.Errorf("read usage workers: %w", err)
		}
		models, ok := byWorker[w.ID]
		if !ok {
			continue
		}
		w.Models, w.ToolCalls = models, calls[w.ID]
		out.Workers = append(out.Workers, w)
	}
	return out, wr.Err()
}

// workerToolCalls counts the tool calls each worker has logged.
func (s *Store) workerToolCalls(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT worker_id, COUNT(*) FROM worker_call_logs WHERE kind = 'tool_call' GROUP BY worker_id`)
	if err != nil {
		return nil, fmt.Errorf("count worker tool calls: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("count worker tool calls: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}
