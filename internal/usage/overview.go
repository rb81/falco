// This file builds the overview shown on the Usage page of the settings: what
// the agent itself and each worker used, as model calls, tokens and tool calls.
// Tool calls are counted from the records the conversation and the workers
// already keep, so nothing extra is stored.
package usage

import (
	"context"
	"fmt"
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
