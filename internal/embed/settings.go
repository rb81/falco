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

// The accelerator choices: automatic uses a GPU when the engine finds one;
// CPU keeps the engine off the GPU.
const (
	AcceleratorAuto = "auto"
	AcceleratorCPU  = "cpu"
)

// Settings is the stored configuration.
type Settings struct {
	// Enabled turns the background queue on. Off stops the work and unloads the
	// engine; vectors already stored stay until they are cleared.
	Enabled bool
	// Paused stops indexing without turning anything off: vectors already
	// stored keep working for search, and the queue waits to be resumed.
	Paused bool
	// Accelerator is AcceleratorAuto or AcceleratorCPU.
	Accelerator string
	Model       string
	Dims        int
	// Threads is the number of CPU cores used day to day.
	Threads int
	// ReindexThreads is used instead while a full rebuild is running.
	ReindexThreads int
	// Generation grows each time the vectors are cleared.
	Generation int64
	// Reindexing is true from a rebuild until the queue is empty again.
	Reindexing bool
	// Provider is ProviderLocal (the default) or ProviderRemote. Model and
	// Dims always describe the local engine and are kept while a provider is used.
	Provider string
	// RemoteURL, RemoteModel and RemoteDims describe the provider; the key is
	// in the secrets store. RemoteConsent is the statement the user agreed to
	// and RemoteConsentAt when (Unix seconds); zero means no consent.
	RemoteURL, RemoteModel string
	RemoteDims             int
	RemoteConsent          string
	RemoteConsentAt        int64
}

// Remote reports whether the provider is the active source of vectors.
func (st Settings) Remote() bool { return st.Provider == ProviderRemote }

// Active names the vectors in use: the tag and size stored with them. Search
// and the queue only ever use vectors that match, so vectors from another
// provider, model or size are never mixed in.
func (st Settings) Active() (string, int) {
	if st.Remote() {
		return remoteTag(st.RemoteURL, st.RemoteModel), st.RemoteDims
	}
	return st.Model, st.Dims
}

// Update is a change to the settings; nil fields stay as they are.
type Update struct {
	Enabled        *bool
	Paused         *bool
	Accelerator    *string
	Model          *string
	Dims           *int
	Threads        *int
	ReindexThreads *int
	// Provider switches between ProviderLocal and ProviderRemote.
	Provider *string
	// Remote carries the provider details; see RemoteUpdate.
	Remote *RemoteUpdate
}

// RemoteUpdate sets or changes the provider. Choosing it, or changing its
// address or model, needs Consent and a passed test (see TestRemote); the
// vector size comes from that test. APIKey nil keeps the stored key.
type RemoteUpdate struct {
	URL, Model string
	APIKey     *string
	Consent    bool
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
	err := q.QueryRowContext(ctx, `SELECT enabled, paused, accelerator, model, dims, threads, reindex_threads, generation, reindexing,
		provider, remote_url, remote_model, remote_dims, remote_consent, remote_consent_at
		FROM embed_settings WHERE id = 1`).Scan(&st.Enabled, &st.Paused, &st.Accelerator, &st.Model, &st.Dims, &st.Threads, &st.ReindexThreads, &st.Generation, &st.Reindexing,
		&st.Provider, &st.RemoteURL, &st.RemoteModel, &st.RemoteDims, &st.RemoteConsent, &st.RemoteConsentAt)
	if err != nil {
		return Settings{}, fmt.Errorf("read embedding settings: %w", err)
	}
	return st, nil
}

// Configure applies a change. A new model or vector size clears the vectors and
// queues every chunk again, as one step, so search never mixes old and new.
func (s *Service) Configure(ctx context.Context, u Update) (Settings, error) {
	// The key is stored before the transaction (the secrets store uses the same
	// database) and only once consent and a passed test are known; a key left
	// behind by a later failure is unused.
	if u.Remote != nil && u.Remote.APIKey != nil {
		if !u.Remote.Consent {
			return Settings{}, ErrConsent
		}
		if _, ok := s.passedTest(u.Remote.URL, strings.TrimSpace(u.Remote.Model)); !ok {
			return Settings{}, ErrNotTested
		}
		if s.keys == nil {
			return Settings{}, errors.New("no place to store the API key")
		}
		if err := s.keys.Set(ctx, keyScope, keyName, []byte(*u.Remote.APIKey)); err != nil {
			return Settings{}, errors.New("the API key could not be stored")
		}
	}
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
	withdrawn := false
	if u.Provider != nil {
		if *u.Provider != ProviderLocal && *u.Provider != ProviderRemote {
			return Settings{}, ErrInvalid
		}
		// Going back to local withdraws consent at once.
		if *u.Provider == ProviderLocal && st.Remote() {
			st.Provider, st.RemoteConsent, st.RemoteConsentAt, st.RemoteDims = ProviderLocal, "", 0, 0
			withdrawn = true
		}
		if *u.Provider == ProviderRemote {
			st.Provider = ProviderRemote
		}
	}
	if err := s.applyRemote(&st, u.Remote); err != nil {
		return Settings{}, err
	}
	if u.Enabled != nil {
		st.Enabled = *u.Enabled
	}
	if u.Paused != nil {
		st.Paused = *u.Paused
	}
	if u.Accelerator != nil {
		st.Accelerator = *u.Accelerator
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
	if (st.Accelerator != AcceleratorAuto && st.Accelerator != AcceleratorCPU) || !ok || !model.ValidDims(st.Dims) || st.Threads < 1 || st.Threads > 64 || st.ReindexThreads < 1 || st.ReindexThreads > 64 {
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
	if _, err := tx.ExecContext(ctx, `UPDATE embed_settings SET enabled = ?, paused = ?, accelerator = ?, model = ?, dims = ?, threads = ?, reindex_threads = ?,
		generation = ?, reindexing = ?,
		provider = ?, remote_url = ?, remote_model = ?, remote_dims = ?, remote_consent = ?, remote_consent_at = ? WHERE id = 1`,
		st.Enabled, st.Paused, st.Accelerator, st.Model, st.Dims, st.Threads, st.ReindexThreads, st.Generation, st.Reindexing,
		st.Provider, st.RemoteURL, st.RemoteModel, st.RemoteDims, st.RemoteConsent, st.RemoteConsentAt); err != nil {
		return Settings{}, fmt.Errorf("save embedding settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, fmt.Errorf("commit settings change: %w", err)
	}
	if withdrawn && s.keys != nil {
		_ = s.keys.Delete(ctx, keyScope, keyName)
	}
	if st.Paused || !st.Enabled || newTag != oldTag {
		s.interrupt()
	}
	s.wakeUp()
	return st, nil
}

// applyRemote validates and applies provider details to st. A new provider,
// address or model needs consent and a passed test for exactly those values;
// the vector size is taken from the test. A bare key change needs the consent
// already on record.
func (s *Service) applyRemote(st *Settings, r *RemoteUpdate) error {
	if st.Remote() && r == nil && st.RemoteConsentAt == 0 {
		// Choosing the provider without saying where it is.
		return ErrConsent
	}
	if r == nil {
		return nil
	}
	model := strings.TrimSpace(r.Model)
	if _, err := parseRemoteURL(r.URL); err != nil || model == "" || len(model) > maxModelBytes {
		return ErrInvalid
	}
	if r.URL == st.RemoteURL && model == st.RemoteModel && st.RemoteConsentAt != 0 && st.Remote() {
		return nil
	}
	if !r.Consent {
		return ErrConsent
	}
	dims, ok := s.passedTest(r.URL, model)
	if !ok {
		return ErrNotTested
	}
	st.Provider, st.RemoteURL, st.RemoteModel, st.RemoteDims = ProviderRemote, r.URL, model, dims
	st.RemoteConsent, st.RemoteConsentAt = ConsentText, time.Now().Unix()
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
