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
	"strings"
	"time"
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
	// Model and Dims describe the built-in engine and are kept while a provider is used.
	Model string
	Dims  int
	// Threads is the number of CPU cores used day to day.
	Threads int
	// ReindexThreads is used instead while a full rebuild is running.
	ReindexThreads int
	// Generation grows each time the vectors are cleared.
	Generation int64
	// Reindexing is true from a rebuild until the queue is empty again.
	Reindexing bool
	// Provider is ProviderLocal (the default) or ProviderInference.
	Provider string
	// ProviderInstance is the inference provider (a plugin instance) and
	// ProviderModel its embedding model; ProviderDims is the vector size found
	// by the test. ProviderConsent is the statement the user agreed to and
	// ProviderConsentAt when (Unix seconds); zero means no consent.
	ProviderInstance, ProviderModel string
	ProviderDims                    int
	ProviderConsent                 string
	ProviderConsentAt               int64
}

// UsesProvider reports whether an inference provider is the active source of vectors.
func (st Settings) UsesProvider() bool { return st.Provider == ProviderInference }

// Active names the vectors in use: the tag and size stored with them. Search
// and the queue only ever use vectors that match, so vectors from another
// provider, model or size are never mixed in.
func (st Settings) Active() (string, int) {
	if st.UsesProvider() {
		return providerTag(st.ProviderInstance, st.ProviderModel), st.ProviderDims
	}
	return st.Model, st.Dims
}

// Update is a change to the settings; nil fields stay as they are.
type Update struct {
	Enabled        *bool
	Paused         *bool
	Model          *string
	Dims           *int
	Threads        *int
	ReindexThreads *int
	// Provider switches between ProviderLocal and ProviderInference.
	Provider *string
	// Choice carries the provider details; see ProviderChoice.
	Choice *ProviderChoice
}

// ProviderChoice sets or changes the provider. Choosing it, or changing the
// provider or model, needs Consent and a passed test (see TestProvider); the
// vector size comes from that test.
type ProviderChoice struct {
	Instance, Model string
	Consent         bool
}

// Counts says where the chunks stand.
type Counts struct {
	Total, Done, Pending, Skipped, Failed int
}

// KindCounts says where the chunks of one content kind stand, for example the
// bundled help center ("help") or Library files ("library").
type KindCounts struct {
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
	err := q.QueryRowContext(ctx, `SELECT enabled, paused, model, dims, threads, reindex_threads, generation, reindexing,
		provider, provider_instance, provider_model, provider_dims, provider_consent, provider_consent_at
		FROM embed_settings WHERE id = 1`).Scan(&st.Enabled, &st.Paused, &st.Model, &st.Dims, &st.Threads, &st.ReindexThreads, &st.Generation, &st.Reindexing,
		&st.Provider, &st.ProviderInstance, &st.ProviderModel, &st.ProviderDims, &st.ProviderConsent, &st.ProviderConsentAt)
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
	if u.Provider != nil {
		if *u.Provider != ProviderLocal && *u.Provider != ProviderInference {
			return Settings{}, ErrInvalid
		}
		// Going back to the built-in engine withdraws consent at once.
		if *u.Provider == ProviderLocal && st.UsesProvider() {
			st.Provider, st.ProviderConsent, st.ProviderConsentAt, st.ProviderDims = ProviderLocal, "", 0, 0
		}
		if *u.Provider == ProviderInference {
			st.Provider = ProviderInference
		}
	}
	if err := s.applyProvider(&st, u.Choice); err != nil {
		return Settings{}, err
	}
	if u.Enabled != nil {
		st.Enabled = *u.Enabled
	}
	if u.Paused != nil {
		st.Paused = *u.Paused
	}
	if u.Model != nil {
		st.Model = *u.Model
		// A new model starts at its own default size unless a size is given.
		if m, ok := Lookup(st.Model); ok && u.Dims == nil {
			st.Dims = m.DefaultDims
		}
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
	oldTag, oldDims := old.Active()
	newTag, newDims := st.Active()
	if newTag != oldTag || newDims != oldDims {
		if err := rebuild(ctx, tx); err != nil {
			return Settings{}, err
		}
		st.Generation, st.Reindexing = old.Generation+1, true
	}
	if _, err := tx.ExecContext(ctx, `UPDATE embed_settings SET enabled = ?, paused = ?, model = ?, dims = ?, threads = ?, reindex_threads = ?,
		generation = ?, reindexing = ?,
		provider = ?, provider_instance = ?, provider_model = ?, provider_dims = ?, provider_consent = ?, provider_consent_at = ? WHERE id = 1`,
		st.Enabled, st.Paused, st.Model, st.Dims, st.Threads, st.ReindexThreads, st.Generation, st.Reindexing,
		st.Provider, st.ProviderInstance, st.ProviderModel, st.ProviderDims, st.ProviderConsent, st.ProviderConsentAt); err != nil {
		return Settings{}, fmt.Errorf("save embedding settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, fmt.Errorf("commit settings change: %w", err)
	}
	if st.Paused || !st.Enabled || newTag != oldTag {
		s.interrupt()
	}
	s.wakeUp()
	return st, nil
}

// applyProvider validates and applies provider details to st. A new provider
// or model needs consent and a passed test for exactly those values; the vector
// size is taken from the test. Choosing the provider without saying which one
// needs consent already on record.
func (s *Service) applyProvider(st *Settings, c *ProviderChoice) error {
	if st.UsesProvider() && c == nil && st.ProviderConsentAt == 0 {
		return ErrConsent
	}
	if c == nil {
		return nil
	}
	model := strings.TrimSpace(c.Model)
	if c.Instance == "" || len(c.Instance) > maxInstanceBytes || model == "" || len(model) > maxModelBytes {
		return ErrInvalid
	}
	if c.Instance == st.ProviderInstance && model == st.ProviderModel && st.ProviderConsentAt != 0 && st.ProviderConsent == ConsentText && st.UsesProvider() {
		return nil
	}
	if !c.Consent {
		return ErrConsent
	}
	dims, ok := s.passedTest(c.Instance, model)
	if !ok {
		return ErrNotTested
	}
	st.Provider, st.ProviderInstance, st.ProviderModel, st.ProviderDims = ProviderInference, c.Instance, model, dims
	st.ProviderConsent, st.ProviderConsentAt = ConsentText, time.Now().Unix()
	return nil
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

// Clear deletes every vector and starts indexing again from scratch, using the
// higher thread count until the queue is empty. A paused index is resumed, so
// one press always leaves the work running. If embeddings are switched off,
// the vectors are deleted and nothing is rebuilt until they are switched on.
func (s *Service) Clear(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin clear: %w", err)
	}
	defer tx.Rollback()
	if err := rebuild(ctx, tx); err != nil {
		return err
	}
	// generation grows so a batch still in flight is thrown away.
	if _, err := tx.ExecContext(ctx, `UPDATE embed_settings SET generation = generation + 1, reindexing = 1, paused = 0 WHERE id = 1`); err != nil {
		return fmt.Errorf("save clear: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit clear: %w", err)
	}
	s.interrupt()
	s.wakeUp()
	return nil
}

// RetryFailed queues the failed chunks again.
func (s *Service) RetryFailed(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE content_chunks SET embed_state = 'pending', embed_reason = '' WHERE embed_state = 'failed'`); err != nil {
		return fmt.Errorf("retry failed chunks: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_index_queue SET state='pending', reason='' WHERE state='failed'`); err != nil {
		return fmt.Errorf("retry failed chat turns: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mail_index_failures`); err != nil {
		return fmt.Errorf("retry failed mail: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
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

// CountsByKind reports how many chunks of each content kind are in each state,
// in one query. The settings page shows it so every embedding source is
// visible, including the bundled help center, whose chunks are only part of
// the aggregate Counts.
func (s *Service) CountsByKind(ctx context.Context) (map[string]KindCounts, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.kind, count(*),
		coalesce(sum(c.embed_state = 'done'), 0), coalesce(sum(c.embed_state = 'pending'), 0),
		coalesce(sum(c.embed_state = 'skipped'), 0), coalesce(sum(c.embed_state = 'failed'), 0)
		FROM content_chunks c JOIN content_items i ON i.id = c.item_id GROUP BY i.kind`)
	if err != nil {
		return nil, fmt.Errorf("count chunks by kind: %w", err)
	}
	defer rows.Close()
	out := map[string]KindCounts{}
	for rows.Next() {
		var kind string
		var c KindCounts
		if err := rows.Scan(&kind, &c.Total, &c.Done, &c.Pending, &c.Skipped, &c.Failed); err != nil {
			return nil, fmt.Errorf("scan chunk counts by kind: %w", err)
		}
		out[kind] = c
	}
	return out, rows.Err()
}

// FailureReasons lists why chunks failed, most common first, so the settings
// page can say what went wrong without listing every chunk.
func (s *Service) FailureReasons(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT reason, sum(n) FROM (
 SELECT embed_reason AS reason, count(*) AS n FROM content_chunks WHERE embed_state = 'failed' GROUP BY embed_reason
 UNION ALL SELECT reason, count(*) FROM chat_index_queue WHERE state='failed' GROUP BY reason
 ) GROUP BY reason`)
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
