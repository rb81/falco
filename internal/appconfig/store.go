// Package appconfig stores role models, worker models, model catalog cache and runtime limits.
package appconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/workers"
)

var (
	// ErrNotFound means the requested configuration entry does not exist.
	ErrNotFound = errors.New("appconfig: not found")
	// ErrInvalid means configuration input failed validation or bounds checks.
	ErrInvalid = errors.New("appconfig: invalid configuration")
)

const (
	RoleOrchestrator = "orchestrator"
	RoleWorker       = "worker"
	// RoleGuardian is the model that judges inbound material against a policy.
	RoleGuardian = "guardian"
)

// RoleModel binds an agent role to an inference plugin instance, model and streaming preference.
type RoleModel struct {
	Role       string
	InstanceID string
	Model      string
	Stream     bool
	Options    json.RawMessage
	UpdatedAt  time.Time
}

// WorkerModel defines a named worker model preset selectable by the orchestrator when spawning.
type WorkerModel struct {
	Name         string
	SortOrder    int
	InstanceID   string
	Model        string
	Capabilities []string
	Stream       bool
	Options      json.RawMessage
	UpdatedAt    time.Time
	// Mode is ModeAgent (tools allowed, the default) or ModeOneShot (a single
	// request with no tools). Notes is optional text telling the agent how to
	// use this worker.
	Mode  string
	Notes string
	// Structured overrides the automatic structured-output choice for this
	// preset: StructuredAuto (follow the model list), StructuredOn or StructuredOff.
	Structured string
	// Inputs lists what the model can take in: text, image and audio. Empty
	// means text only. Capabilities above are what it can make.
	Inputs []string
	// Inherit marks the built-in general worker: it has no model of its own
	// and uses the main agent's model.
	Inherit bool
}

// GeneralWorker is the name of the built-in worker that uses the main
// agent's model. It is always available, so there is always a worker to
// delegate to.
const GeneralWorker = "general"

// generalNotes tells the agent what the built-in worker is for.
const generalNotes = "General-purpose worker that uses the same model as you. Text in, text out, with tools."

// Input types a worker model can take. Text is always accepted.
var inputTypes = []string{"text", "image", "audio"}

// generalWorkerModel returns the built-in worker preset.
func generalWorkerModel() WorkerModel {
	return WorkerModel{Name: GeneralWorker, Capabilities: []string{"text"}, Inputs: []string{"text"},
		Mode: ModeAgent, Notes: generalNotes, Inherit: true}
}

// normalizeInputs checks an input list (each type at most once) and returns
// it with text first, since text is always accepted. An empty list means
// text only.
func normalizeInputs(inputs []string) ([]string, error) {
	seen := map[string]bool{}
	for _, in := range inputs {
		if !slices.Contains(inputTypes, in) || seen[in] {
			return nil, ErrInvalid
		}
		seen[in] = true
	}
	out := []string{"text"}
	for _, in := range inputTypes[1:] {
		if seen[in] {
			out = append(out, in)
		}
	}
	return out, nil
}

// Structured-output settings. An empty value means StructuredAuto.
const (
	StructuredAuto = "auto"
	StructuredOn   = "on"
	StructuredOff  = "off"
)

// Worker modes. An empty mode means ModeAgent.
const (
	ModeAgent   = "agent"
	ModeOneShot = "one-shot"
	maxNotes    = 1000
)

// CatalogCache stores a cached model suggestion list (for example the reference model list).
type CatalogCache struct {
	Source    string
	Models    json.RawMessage
	FetchedAt time.Time
}

// RuntimeSettings stores configurable agent, worker, chunking and context-pruning limits.
type RuntimeSettings struct {
	MaxConcurrentWorkers     int
	MaxOrchestratorToolCalls int
	DefaultWorkerToolCalls   int
	DefaultWorkerSeconds     int
	MaxWorkerToolCalls       int
	MaxWorkerSeconds         int
	MaxModelRetries          int
	LoopThreshold            int
	ChunkTokens              int
	PruneTriggerPercent      int
	PruneTargetPercent       int
	UpdatedAt                time.Time
}

// DefaultRuntimeSettings returns Section 1A's starting limits and thresholds.
func DefaultRuntimeSettings() RuntimeSettings {
	return RuntimeSettings{
		MaxConcurrentWorkers:     4,
		MaxOrchestratorToolCalls: 25,
		DefaultWorkerToolCalls:   20,
		DefaultWorkerSeconds:     600,
		MaxWorkerToolCalls:       100,
		MaxWorkerSeconds:         3600,
		MaxModelRetries:          3,
		LoopThreshold:            3,
		ChunkTokens:              2000,
		PruneTriggerPercent:      80,
		PruneTargetPercent:       60,
	}
}

// Store persists application-level model and runtime configuration in SQLite.
type Store struct {
	db *sql.DB
}

// NewStore creates a configuration store over an initialized v10 database.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// SetRole configures the inference instance, model and streaming default for an agent role.
func (s *Store) SetRole(ctx context.Context, cfg RoleModel) error {
	if (cfg.Role != RoleOrchestrator && cfg.Role != RoleWorker && cfg.Role != RoleGuardian) ||
		!validText(cfg.InstanceID, 128) || !validText(cfg.Model, 256) {
		return ErrInvalid
	}
	opts, err := normalizeJSONObject(cfg.Options)
	if err != nil {
		return err
	}
	if err := s.requireInferenceInstance(ctx, cfg.InstanceID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO model_roles(role, instance_id, model, stream, options_json, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(role) DO UPDATE SET
			instance_id = excluded.instance_id,
			model = excluded.model,
			stream = excluded.stream,
			options_json = excluded.options_json,
			updated_at = excluded.updated_at`,
		cfg.Role, cfg.InstanceID, cfg.Model, cfg.Stream, string(opts), now); err != nil {
		return fmt.Errorf("save model role: %w", err)
	}
	return nil
}

// GetRole returns the configured model for a role, or ErrNotFound if unconfigured.
func (s *Store) GetRole(ctx context.Context, role string) (RoleModel, error) {
	if role != RoleOrchestrator && role != RoleWorker && role != RoleGuardian {
		return RoleModel{}, ErrInvalid
	}
	var cfg RoleModel
	var opts, updated string
	err := s.db.QueryRowContext(ctx, `SELECT role, instance_id, model, stream, options_json, updated_at
		FROM model_roles WHERE role = ?`, role).
		Scan(&cfg.Role, &cfg.InstanceID, &cfg.Model, &cfg.Stream, &opts, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleModel{}, ErrNotFound
	}
	if err != nil {
		return RoleModel{}, fmt.Errorf("read model role: %w", err)
	}
	cfg.Options = json.RawMessage(opts)
	cfg.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return RoleModel{}, err
	}
	return cfg, nil
}

// wantsMedia reports whether a capability list makes images or audio. Such a
// preset must be one-shot: media calls offer no tools.
func wantsMedia(capabilities []string) bool {
	for _, c := range capabilities {
		if c == "image" || c == "audio" {
			return true
		}
	}
	return false
}

// ProducesOutput reports whether a capability list names at least one output
// modality a worker can produce: text, image or audio.
func ProducesOutput(capabilities []string) bool {
	for _, c := range capabilities {
		if c == "text" || c == "image" || c == "audio" {
			return true
		}
	}
	return false
}

// PutWorkerModel creates or updates a named worker model preset.
func (s *Store) PutWorkerModel(ctx context.Context, wm WorkerModel) error {
	if !validText(wm.Name, 128) || !validText(wm.InstanceID, 128) || !validText(wm.Model, 256) ||
		wm.SortOrder < 0 || len(wm.Capabilities) == 0 || len(wm.Capabilities) > 16 {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(wm.Capabilities))
	for _, capName := range wm.Capabilities {
		if !validText(capName, 64) || seen[capName] {
			return ErrInvalid
		}
		seen[capName] = true
	}
	opts, err := normalizeJSONObject(wm.Options)
	if err != nil {
		return err
	}
	capsJSON, err := json.Marshal(wm.Capabilities)
	if err != nil {
		return err
	}
	inputs, err := normalizeInputs(wm.Inputs)
	if err != nil {
		return err
	}
	inputsJSON, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	if wm.Mode == "" {
		wm.Mode = ModeAgent
	}
	if wm.Structured == "" {
		wm.Structured = StructuredAuto
	}
	if (wm.Structured != StructuredAuto && wm.Structured != StructuredOn && wm.Structured != StructuredOff) ||
		(wm.Mode != ModeAgent && wm.Mode != ModeOneShot) || len(wm.Notes) > maxNotes || !validNotes(wm.Notes) {
		return ErrInvalid
	}
	if wantsMedia(wm.Capabilities) && wm.Mode != ModeOneShot {
		return ErrInvalid
	}
	if err := s.requireInferenceInstance(ctx, wm.InstanceID); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save worker model: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_models
		(name, sort_order, instance_id, model, capabilities_json, stream, options_json, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			sort_order = excluded.sort_order,
			instance_id = excluded.instance_id,
			model = excluded.model,
			capabilities_json = excluded.capabilities_json,
			stream = excluded.stream,
			options_json = excluded.options_json,
			updated_at = excluded.updated_at`,
		wm.Name, wm.SortOrder, wm.InstanceID, wm.Model, string(capsJSON), wm.Stream, string(opts), now); err != nil {
		return fmt.Errorf("save worker model: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_model_extras (name, mode, notes, structured, inputs_json) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET mode = excluded.mode, notes = excluded.notes, structured = excluded.structured,
			inputs_json = excluded.inputs_json`,
		wm.Name, wm.Mode, wm.Notes, wm.Structured, string(inputsJSON)); err != nil {
		return fmt.Errorf("save worker model mode: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save worker model: %w", err)
	}
	return nil
}

// validNotes accepts printable text, newlines and tabs, without NUL.
func validNotes(text string) bool {
	for _, r := range text {
		if r == 0 || (r < 32 && r != '\n' && r != '\t') {
			return false
		}
	}
	return true
}

// ListWorkerModels returns configured worker model presets in display/default order.
func (s *Store) ListWorkerModels(ctx context.Context) ([]WorkerModel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.name, m.sort_order, m.instance_id, m.model, m.capabilities_json, m.stream, m.options_json, m.updated_at,
		COALESCE(x.mode, 'agent'), COALESCE(x.notes, ''), COALESCE(x.structured, 'auto'), COALESCE(x.inputs_json, '["text"]')
		FROM worker_models m LEFT JOIN worker_model_extras x ON x.name = m.name ORDER BY m.sort_order, m.name`)
	if err != nil {
		return nil, fmt.Errorf("list worker models: %w", err)
	}
	defer rows.Close()
	var list []WorkerModel
	for rows.Next() {
		var wm WorkerModel
		var capsJSON, opts, updated, inputsJSON string
		if err := rows.Scan(&wm.Name, &wm.SortOrder, &wm.InstanceID, &wm.Model, &capsJSON, &wm.Stream, &opts, &updated, &wm.Mode, &wm.Notes, &wm.Structured, &inputsJSON); err != nil {
			return nil, fmt.Errorf("scan worker model: %w", err)
		}
		if err := json.Unmarshal([]byte(capsJSON), &wm.Capabilities); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(inputsJSON), &wm.Inputs); err != nil {
			return nil, err
		}
		wm.Options = json.RawMessage(opts)
		wm.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return nil, err
		}
		list = append(list, wm)
	}
	return list, rows.Err()
}

// AvailableWorkerModels returns the configured presets followed by the
// built-in general worker, unless a preset of the same name replaces it.
func (s *Store) AvailableWorkerModels(ctx context.Context) ([]WorkerModel, error) {
	list, err := s.ListWorkerModels(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(list, func(wm WorkerModel) bool { return wm.Name == GeneralWorker }) {
		list = append(list, generalWorkerModel())
	}
	return list, nil
}

// ResolveWorkerModel looks up a named worker model, or returns the first
// configured preset when name is empty (ErrNotFound when there is none). The
// built-in general worker resolves by name.
func (s *Store) ResolveWorkerModel(ctx context.Context, name string) (WorkerModel, error) {
	list, err := s.ListWorkerModels(ctx)
	if err != nil {
		return WorkerModel{}, err
	}
	if name == "" {
		if len(list) == 0 {
			return WorkerModel{}, ErrNotFound
		}
		return list[0], nil
	}
	if idx := slices.IndexFunc(list, func(wm WorkerModel) bool { return wm.Name == name }); idx >= 0 {
		return list[idx], nil
	}
	if name == GeneralWorker {
		return generalWorkerModel(), nil
	}
	return WorkerModel{}, ErrNotFound
}

// DeleteWorkerModel removes a named worker model preset.
func (s *Store) DeleteWorkerModel(ctx context.Context, name string) error {
	if !validText(name, 128) {
		return ErrInvalid
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM worker_model_extras WHERE name = ?`, name); err != nil {
		return fmt.Errorf("delete worker model mode: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM worker_models WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("delete worker model: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SaveCatalog stores a bounded JSON model suggestion array in model_catalog_cache.
func (s *Store) SaveCatalog(ctx context.Context, source string, models json.RawMessage) error {
	if !validText(source, 64) || len(models) == 0 || len(models) > 4<<20 || !utf8.Valid(models) || !json.Valid(models) {
		return ErrInvalid
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO model_catalog_cache(source, models_json, fetched_at)
		VALUES (?, ?, ?)
		ON CONFLICT(source) DO UPDATE SET models_json = excluded.models_json, fetched_at = excluded.fetched_at`,
		source, string(models), now); err != nil {
		return fmt.Errorf("save model catalog: %w", err)
	}
	return nil
}

// GetCatalog returns the cached model catalog for source, or ErrNotFound.
func (s *Store) GetCatalog(ctx context.Context, source string) (CatalogCache, error) {
	if !validText(source, 64) {
		return CatalogCache{}, ErrInvalid
	}
	var c CatalogCache
	var models, fetched string
	err := s.db.QueryRowContext(ctx, `SELECT source, models_json, fetched_at FROM model_catalog_cache WHERE source = ?`, source).
		Scan(&c.Source, &models, &fetched)
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogCache{}, ErrNotFound
	}
	if err != nil {
		return CatalogCache{}, fmt.Errorf("read model catalog: %w", err)
	}
	c.Models = json.RawMessage(models)
	c.FetchedAt, err = time.Parse(time.RFC3339Nano, fetched)
	if err != nil {
		return CatalogCache{}, err
	}
	return c, nil
}

// NewestCatalog returns the most recently fetched cached catalog of any
// source, or ErrNotFound. It lets a list stored under an older source name
// (before the list came from a plugin) still be used until a fresh one loads.
func (s *Store) NewestCatalog(ctx context.Context) (CatalogCache, error) {
	var source string
	err := s.db.QueryRowContext(ctx, `SELECT source FROM model_catalog_cache ORDER BY fetched_at DESC LIMIT 1`).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogCache{}, ErrNotFound
	}
	if err != nil {
		return CatalogCache{}, fmt.Errorf("read model catalog: %w", err)
	}
	return s.GetCatalog(ctx, source)
}

// GetRuntimeSettings returns saved runtime settings, or Section 1A defaults if not yet customized.
func (s *Store) GetRuntimeSettings(ctx context.Context) (RuntimeSettings, error) {
	var rs RuntimeSettings
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT max_concurrent_workers, max_orchestrator_tool_calls,
		default_worker_tool_calls, default_worker_seconds, max_worker_tool_calls, max_worker_seconds,
		max_model_retries, loop_threshold, chunk_tokens, prune_trigger_percent, prune_target_percent, updated_at
		FROM runtime_settings WHERE id = 1`).
		Scan(&rs.MaxConcurrentWorkers, &rs.MaxOrchestratorToolCalls,
			&rs.DefaultWorkerToolCalls, &rs.DefaultWorkerSeconds, &rs.MaxWorkerToolCalls, &rs.MaxWorkerSeconds,
			&rs.MaxModelRetries, &rs.LoopThreshold, &rs.ChunkTokens, &rs.PruneTriggerPercent,
			&rs.PruneTargetPercent, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultRuntimeSettings(), nil
	}
	if err != nil {
		return RuntimeSettings{}, fmt.Errorf("read runtime settings: %w", err)
	}
	rs.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return RuntimeSettings{}, err
	}
	return rs, nil
}

// SetRuntimeSettings validates hard ceilings and persists runtime settings.
func (s *Store) SetRuntimeSettings(ctx context.Context, rs RuntimeSettings) error {
	if rs.MaxConcurrentWorkers < 1 || rs.MaxConcurrentWorkers > 64 ||
		rs.MaxOrchestratorToolCalls < 1 || rs.MaxOrchestratorToolCalls > 1000 ||
		rs.MaxWorkerToolCalls < 1 || rs.MaxWorkerToolCalls > workers.MaxToolCalls ||
		rs.DefaultWorkerToolCalls < 1 || rs.DefaultWorkerToolCalls > rs.MaxWorkerToolCalls ||
		rs.MaxWorkerSeconds < 1 || rs.MaxWorkerSeconds > workers.MaxRunSeconds ||
		rs.DefaultWorkerSeconds < 1 || rs.DefaultWorkerSeconds > rs.MaxWorkerSeconds ||
		rs.MaxModelRetries < 0 || rs.MaxModelRetries > 10 ||
		rs.LoopThreshold < 2 || rs.LoopThreshold > 100 ||
		rs.ChunkTokens < 100 || rs.ChunkTokens > 32000 ||
		rs.PruneTargetPercent < 1 || rs.PruneTargetPercent >= rs.PruneTriggerPercent ||
		rs.PruneTriggerPercent > 100 {
		return ErrInvalid
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO runtime_settings
		(id, max_concurrent_workers, max_orchestrator_tool_calls, default_worker_tool_calls,
		 default_worker_seconds, max_worker_tool_calls, max_worker_seconds, max_model_retries,
		 loop_threshold, chunk_tokens, prune_trigger_percent, prune_target_percent, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			max_concurrent_workers = excluded.max_concurrent_workers,
			max_orchestrator_tool_calls = excluded.max_orchestrator_tool_calls,
			default_worker_tool_calls = excluded.default_worker_tool_calls,
			default_worker_seconds = excluded.default_worker_seconds,
			max_worker_tool_calls = excluded.max_worker_tool_calls,
			max_worker_seconds = excluded.max_worker_seconds,
			max_model_retries = excluded.max_model_retries,
			loop_threshold = excluded.loop_threshold,
			chunk_tokens = excluded.chunk_tokens,
			prune_trigger_percent = excluded.prune_trigger_percent,
			prune_target_percent = excluded.prune_target_percent,
			updated_at = excluded.updated_at`,
		rs.MaxConcurrentWorkers, rs.MaxOrchestratorToolCalls, rs.DefaultWorkerToolCalls,
		rs.DefaultWorkerSeconds, rs.MaxWorkerToolCalls, rs.MaxWorkerSeconds, rs.MaxModelRetries,
		rs.LoopThreshold, rs.ChunkTokens, rs.PruneTriggerPercent, rs.PruneTargetPercent, now); err != nil {
		return fmt.Errorf("save runtime settings: %w", err)
	}
	return nil
}

// requireInferenceInstance verifies that instanceID names an installed inference plugin instance.
func (s *Store) requireInferenceInstance(ctx context.Context, instanceID string) error {
	var adapter string
	err := s.db.QueryRowContext(ctx, `SELECT p.adapter FROM plugin_instances i
		JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE i.id = ?`, instanceID).Scan(&adapter)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("check inference instance: %w", err)
	}
	if adapter != "inference" {
		return ErrInvalid
	}
	return nil
}

// validText checks nonempty, trimmed, valid UTF-8 strings within max bytes.
func validText(s string, max int) bool {
	return len(s) > 0 && len(s) <= max && utf8.ValidString(s) &&
		s == strings.TrimSpace(s) && !strings.ContainsRune(s, 0)
}

// normalizeJSONObject validates an optional JSON object field, defaulting empty to "{}".
func normalizeJSONObject(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if len(raw) > 64<<10 || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, ErrInvalid
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, ErrInvalid
	}
	return raw, nil
}

// SaveInstanceModels stores the model facts a provider instance reported. The
// row is removed with the instance. An empty list clears it.
func (s *Store) SaveInstanceModels(ctx context.Context, instanceID string, models json.RawMessage) error {
	if !validText(instanceID, 128) || len(models) > 4<<20 || !utf8.Valid(models) || (len(models) > 0 && !json.Valid(models)) {
		return ErrInvalid
	}
	if len(models) == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM instance_model_facts WHERE instance_id = ?`, instanceID)
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO instance_model_facts(instance_id, models_json, fetched_at)
		VALUES (?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET models_json = excluded.models_json, fetched_at = excluded.fetched_at`,
		instanceID, string(models), now); err != nil {
		return fmt.Errorf("save instance model facts: %w", err)
	}
	return nil
}

// GetInstanceModels returns the stored model facts of one instance, or nil.
func (s *Store) GetInstanceModels(ctx context.Context, instanceID string) (json.RawMessage, error) {
	var models string
	err := s.db.QueryRowContext(ctx, `SELECT models_json FROM instance_model_facts WHERE instance_id = ?`, instanceID).Scan(&models)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read instance model facts: %w", err)
	}
	return json.RawMessage(models), nil
}

// SetContextWindow saves the context size (in tokens) the user chose for a
// model on one provider. A value of zero or less removes the choice, so the
// size is looked up again.
func (s *Store) SetContextWindow(ctx context.Context, instanceID, model string, tokens int64) error {
	if !validText(instanceID, 128) || !validText(model, 256) || tokens > 10_000_000 {
		return ErrInvalid
	}
	if tokens <= 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM model_context_windows WHERE instance_id = ? AND model = ?`, instanceID, model)
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO model_context_windows(instance_id, model, tokens) VALUES (?, ?, ?)
		ON CONFLICT(instance_id, model) DO UPDATE SET tokens = excluded.tokens`, instanceID, model, tokens); err != nil {
		return fmt.Errorf("save context window: %w", err)
	}
	return nil
}

// GetContextWindow returns the context size the user chose for a model, or
// zero when there is none.
func (s *Store) GetContextWindow(ctx context.Context, instanceID, model string) (int64, error) {
	var tokens int64
	err := s.db.QueryRowContext(ctx, `SELECT tokens FROM model_context_windows WHERE instance_id = ? AND model = ?`, instanceID, model).Scan(&tokens)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read context window: %w", err)
	}
	return tokens, nil
}
