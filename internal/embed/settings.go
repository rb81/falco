// This file holds the embedding settings and the actions on the vector index:
// read and change the settings, clear the vectors, rebuild them, retry failed
// chunks, and count where every chunk stands. Changing the model or the vector
// size makes the old vectors useless, so it clears them and queues every chunk
// again in the same transaction; changing only the thread count does not.
package embed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrInvalid means a setting is out of range or names an unknown model.
var ErrInvalid = errors.New("invalid embedding settings")

// Settings is the stored configuration.
type Settings struct {
	// Enabled turns the background queue on. Off stops the work and unloads the
	// engine; vectors already stored stay until they are cleared.
	Enabled bool
	// Paused stops indexing without turning anything off: vectors already
	// stored keep working for search, and the queue waits to be resumed.
	Paused bool
	Model  string
	Dims   int
	// Threads is the number of CPU cores used day to day.
	Threads int
	// ReindexThreads is used instead while a full rebuild is running.
	ReindexThreads int
	// Generation grows each time the vectors are cleared.
	Generation int64
	// Reindexing is true from a rebuild until the queue is empty again.
	Reindexing bool
}

// Update is a change to the settings; nil fields stay as they are.
type Update struct {
	Enabled        *bool
	Paused         *bool
	Model          *string
	Dims           *int
	Threads        *int
	ReindexThreads *int
}

// Counts says where the chunks stand.
type Counts struct {
	Total, Done, Pending, Skipped, Failed int
}

// GetSettings reads the settings.
func (s *Service) GetSettings(ctx context.Context) (Settings, error) {
	return readSettings(ctx, s.db)
}

// queryer is the part of *sql.DB and *sql.Tx the readers need.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readSettings reads the one settings row.
func readSettings(ctx context.Context, q queryer) (Settings, error) {
	var st Settings
	err := q.QueryRowContext(ctx, `SELECT enabled, paused, model, dims, threads, reindex_threads, generation, reindexing
		FROM embed_settings WHERE id = 1`).Scan(&st.Enabled, &st.Paused, &st.Model, &st.Dims, &st.Threads, &st.ReindexThreads, &st.Generation, &st.Reindexing)
	if err != nil {
		return Settings{}, fmt.Errorf("read embedding settings: %w", err)
	}
	return st, nil
}

// Configure applies a change. A new model or vector size clears the vectors and
// queues every chunk again, as one step, so search never mixes old and new.
func (s *Service) Configure(ctx context.Context, u Update) (Settings, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, fmt.Errorf("begin settings change: %w", err)
	}
	defer tx.Rollback()
	st, err := readSettings(ctx, tx)
	if err != nil {
		return Settings{}, err
	}
	old := st
	if u.Enabled != nil {
		st.Enabled = *u.Enabled
	}
	if u.Paused != nil {
		st.Paused = *u.Paused
	}
	if u.Model != nil {
		st.Model = *u.Model
	}
	if u.Dims != nil {
		st.Dims = *u.Dims
	}
	if u.Threads != nil {
		st.Threads = *u.Threads
	}
	if u.ReindexThreads != nil {
		st.ReindexThreads = *u.ReindexThreads
	}
	model, ok := Lookup(st.Model)
	if !ok || !model.ValidDims(st.Dims) || st.Threads < 1 || st.Threads > 64 || st.ReindexThreads < 1 || st.ReindexThreads > 64 {
		return Settings{}, ErrInvalid
	}
	if st.Model != old.Model || st.Dims != old.Dims {
		if err := rebuild(ctx, tx); err != nil {
			return Settings{}, err
		}
		st.Generation, st.Reindexing = old.Generation+1, true
	}
	if _, err := tx.ExecContext(ctx, `UPDATE embed_settings SET enabled = ?, paused = ?, model = ?, dims = ?, threads = ?, reindex_threads = ?,
		generation = ?, reindexing = ? WHERE id = 1`, st.Enabled, st.Paused, st.Model, st.Dims, st.Threads, st.ReindexThreads, st.Generation, st.Reindexing); err != nil {
		return Settings{}, fmt.Errorf("save embedding settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, fmt.Errorf("commit settings change: %w", err)
	}
	if st.Paused || !st.Enabled {
		s.interrupt()
	}
	s.wakeUp()
	return st, nil
}

// rebuild deletes every vector and queues every chunk again.
func rebuild(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_vectors`); err != nil {
		return fmt.Errorf("clear vectors: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE content_chunks SET embed_state = 'pending', embed_reason = '' WHERE embed_state != 'pending' OR embed_reason != ''`); err != nil {
		return fmt.Errorf("queue chunks: %w", err)
	}
	return nil
}

// Reindex clears every vector and embeds all chunks again, using the higher
// thread count until the queue is empty.
func (s *Service) Reindex(ctx context.Context) error {
	return s.reset(ctx, false)
}

// Clear deletes every vector and turns embeddings off. Search falls back to
// keywords. Turning embeddings on again rebuilds them.
func (s *Service) Clear(ctx context.Context) error {
	return s.reset(ctx, true)
}

// reset clears the vectors in one transaction and bumps the generation so any
// batch still in flight is thrown away. off also disables the queue.
func (s *Service) reset(ctx context.Context, off bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin clear: %w", err)
	}
	defer tx.Rollback()
	if err := rebuild(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE embed_settings SET generation = generation + 1, reindexing = ?,
		enabled = CASE WHEN ? THEN 0 ELSE enabled END WHERE id = 1`, !off, off); err != nil {
		return fmt.Errorf("save clear: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit clear: %w", err)
	}
	s.wakeUp()
	return nil
}

// RetryFailed queues the failed chunks again.
func (s *Service) RetryFailed(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE content_chunks SET embed_state = 'pending', embed_reason = '' WHERE embed_state = 'failed'`); err != nil {
		return fmt.Errorf("retry failed chunks: %w", err)
	}
	s.wakeUp()
	return nil
}

// Counts reports how many chunks are in each state.
func (s *Service) Counts(ctx context.Context) (Counts, error) {
	var c Counts
	err := s.db.QueryRowContext(ctx, `SELECT count(*),
		coalesce(sum(embed_state = 'done'), 0), coalesce(sum(embed_state = 'pending'), 0),
		coalesce(sum(embed_state = 'skipped'), 0), coalesce(sum(embed_state = 'failed'), 0)
		FROM content_chunks`).Scan(&c.Total, &c.Done, &c.Pending, &c.Skipped, &c.Failed)
	if err != nil {
		return Counts{}, fmt.Errorf("count chunks: %w", err)
	}
	return c, nil
}

// FailureReasons lists why chunks failed, most common first, so the settings
// page can say what went wrong without listing every chunk.
func (s *Service) FailureReasons(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT embed_reason, count(*) FROM content_chunks WHERE embed_state = 'failed' GROUP BY embed_reason`)
	if err != nil {
		return nil, fmt.Errorf("read failures: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var reason string
		var n int
		if err := rows.Scan(&reason, &n); err != nil {
			return nil, err
		}
		out[reason] = n
	}
	return out, rows.Err()
}
