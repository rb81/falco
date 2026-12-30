// Package plugins manages versioned plugin records, instance settings, approvals and secret redaction.
package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"falco/internal/mailindex"
	"falco/internal/pluginmeta"
	"falco/internal/pluginrt"
	"falco/internal/records"
	"falco/internal/redact"
	"falco/internal/secrets"
	"falco/internal/skills"
)

var (
	// ErrNotFound means the requested plugin or instance does not exist.
	ErrNotFound = errors.New("plugins: not found")
	// ErrConflict means an operation conflicts with immutable digest, version, or deletability rules.
	ErrConflict = errors.New("plugins: conflict")
	// ErrInvalid means plugin input, settings, or permissions failed validation.
	ErrInvalid = errors.New("plugins: invalid input")
	// ErrUnapproved means the instance is disabled or its plugin digest is unapproved.
	ErrUnapproved = errors.New("plugins: instance is disabled or unapproved")
	// ErrRedactionLimit means storing a secret would exceed fail-closed redactor limits.
	ErrRedactionLimit = errors.New("plugins: secret exceeds redaction limits")
)

// Plugin stores one immutable, content-addressed JavaScript plugin version.
type Plugin struct {
	ID      string
	Version string
	Adapter string
	Digest  [sha256.Size]byte
	Source  string
	Meta    pluginmeta.Metadata
	BuiltIn bool
	// Origin names where the plugin came from, for the settings label:
	// OriginBundled, OriginRegistry or OriginUser.
	Origin    string
	CreatedAt time.Time
}

// Origin values record where a plugin came from. BuiltIn stays the coarser
// class the origin checks use (official vs user-added); Origin refines the
// official class into bundled vs registry for the settings label.
const (
	OriginBundled  = "bundled"  // ships inside the Falco binary
	OriginRegistry = "registry" // installed from the official plugin store
	OriginUser     = "user"     // added by the user (third-party upload)
)

// Instance represents one configured plugin instance with non-secret settings and approval state.
type Instance struct {
	ID            string
	PluginID      string
	PluginVersion string
	Name          string
	// Enabled is the effective state: the instance's own switch and its plugin's switch.
	Enabled              bool
	Deletable            bool
	Settings             map[string]any
	ConfiguredSecrets    []string
	ApprovedDigest       [sha256.Size]byte
	PluginDigest         [sha256.Size]byte
	ApprovedHTTPInsecure bool
	ApprovedPrivateNet   bool
	// Access is the instance's access level (see pluginmeta.AccessLevels). It
	// is empty for adapters without levels and never empty for adapters with
	// them: a missing value reads as the adapter's least access.
	Access    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateInstanceInput configures a new plugin instance.
type CreateInstanceInput struct {
	ID                  string
	PluginID            string
	PluginVersion       string
	Name                string
	Enabled             bool
	Deletable           bool
	Settings            map[string]any
	ApprovePermissions  bool
	ApproveHTTPInsecure bool
	ApprovePrivateNet   bool
	// Access selects the access level. Leave it empty to get the adapter's
	// least access; it must be empty for adapters without levels.
	Access string
}

// LiveRedactor maintains the latest validated known-secret redaction snapshot.
type LiveRedactor struct {
	current atomic.Pointer[redact.Redactor]
}

// Snapshot returns the current validated redactor snapshot, or nil if uninitialized.
func (l *LiveRedactor) Snapshot() *redact.Redactor {
	if l == nil {
		return nil
	}
	return l.current.Load()
}

// Store persists plugins, instances, non-secret settings, and coordinates secrets and redaction.
type Store struct {
	db       *sql.DB
	secrets  *secrets.Store
	skills   *skills.Store
	redactor *LiveRedactor
	// registry correlates live plugin calls across every adapter: RuntimeConfig
	// attaches it to each call it builds, so request IDs are tracked in one
	// place instead of a fresh per-call registry that correlates nothing.
	registry           *pluginrt.RequestRegistry
	mu                 sync.Mutex
	authorizationMu    sync.Mutex
	authorizationLocks map[string]*authorizationLock
	// records is the record store; nil in tests that do not use records.
	records *records.Store
	// protected holds the ids of plugins that cannot be uninstalled.
	protected map[string]bool
	// refused holds the ids of retired plugins that cannot be installed.
	refused map[string]bool
	// oauthMu guards the broker's pending consents and access-token cache; it
	// is only held to read or write those maps, never across a network call.
	oauthMu      sync.Mutex
	oauthPending map[string]oauthPending
	oauthTokens  map[string]oauthCachedToken
	// oauthRefreshMu guards oauthRefreshLocks, the per-instance token refresh
	// locks, so one slow provider endpoint stalls only its own instance.
	oauthRefreshMu    sync.Mutex
	oauthRefreshLocks map[string]*oauthRefreshLock
}

type authorizationLock struct {
	mu             sync.Mutex
	changed        chan struct{}
	readers        int
	writer         bool
	waitingWriters int
	users          int
}

// notifyAuthorizationWaiters wakes contenders after readers, writers or waiting writers change.
func (l *authorizationLock) notifyAuthorizationWaiters() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// acquire waits for shared or exclusive access while honoring cancellation and giving waiting writers priority.
func (l *authorizationLock) acquire(ctx context.Context, exclusive bool) (func(), error) {
	l.mu.Lock()
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	if exclusive {
		l.waitingWriters++
	}
	for {
		if err := ctx.Err(); err != nil {
			if exclusive {
				l.waitingWriters--
				l.notifyAuthorizationWaiters()
			}
			l.mu.Unlock()
			return nil, err
		}
		if !l.writer && ((exclusive && l.readers == 0) || (!exclusive && l.waitingWriters == 0)) {
			if exclusive {
				l.waitingWriters--
				l.writer = true
			} else {
				l.readers++
			}
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				if exclusive {
					l.writer = false
				} else {
					l.readers--
				}
				l.notifyAuthorizationWaiters()
				l.mu.Unlock()
			}, nil
		}
		changed := l.changed
		l.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		l.mu.Lock()
	}
}

// acquireAuthorizationIdentity locks one identity and retires unused locks after all holders and waiters leave.
func (s *Store) acquireAuthorizationIdentity(ctx context.Context, key string, exclusive bool) (func(), error) {
	s.authorizationMu.Lock()
	if s.authorizationLocks == nil {
		s.authorizationLocks = make(map[string]*authorizationLock)
	}
	lock := s.authorizationLocks[key]
	if lock == nil {
		lock = &authorizationLock{}
		s.authorizationLocks[key] = lock
	}
	lock.users++
	s.authorizationMu.Unlock()
	retire := func() {
		s.authorizationMu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(s.authorizationLocks, key)
		}
		s.authorizationMu.Unlock()
	}
	release, err := lock.acquire(ctx, exclusive)
	if err != nil {
		retire()
		return nil, err
	}
	return func() { release(); retire() }, nil
}

// acquireInstanceAuthorization locks the plugin before its instance and retries if the instance was recreated.
func (s *Store) acquireInstanceAuthorization(ctx context.Context, instanceID string, exclusive bool) (func(), error) {
	for {
		var pluginID string
		if err := s.db.QueryRowContext(ctx, `SELECT plugin_id FROM plugin_instances WHERE id = ?`, instanceID).Scan(&pluginID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
		releasePlugin, err := s.acquireAuthorizationIdentity(ctx, "plugin:"+pluginID, false)
		if err != nil {
			return nil, err
		}
		releaseInstance, err := s.acquireAuthorizationIdentity(ctx, "instance:"+instanceID, exclusive)
		if err != nil {
			releasePlugin()
			return nil, err
		}
		release := func() {
			releaseInstance()
			releasePlugin()
		}
		var currentPluginID string
		err = s.db.QueryRowContext(ctx, `SELECT plugin_id FROM plugin_instances WHERE id = ?`, instanceID).Scan(&currentPluginID)
		if err == nil && currentPluginID == pluginID {
			return release, nil
		}
		release()
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
	}
}

// AcquireAuthorizationLease prevents changes to one instance or removal/upgrades of its plugin until release.
// Callers must acquire it before reading authorization and must not change that instance or plugin while holding it.
func (s *Store) AcquireAuthorizationLease(ctx context.Context, instanceID string) (func(), error) {
	return s.acquireInstanceAuthorization(ctx, instanceID, false)
}

// AcquireAuthorizationChange excludes leased operations while host code changes one instance's auxiliary grants.
// The holder must release it after the database change and must not call instance-changing store methods while holding it.
func (s *Store) AcquireAuthorizationChange(ctx context.Context, instanceID string) (func(), error) {
	return s.acquireInstanceAuthorization(ctx, instanceID, true)
}

// NewStore creates a plugin store over an initialized v10 database.
// secretsStore and skillsStore may be nil in tests that do not exercise secrets or bundled skills.
func NewStore(db *sql.DB, secretsStore *secrets.Store, skillsStore *skills.Store) *Store {
	return &Store{
		db:           db,
		secrets:      secretsStore,
		skills:       skillsStore,
		redactor:     &LiveRedactor{},
		registry:     pluginrt.NewRequestRegistry(),
		oauthPending: map[string]oauthPending{},
		oauthTokens:  map[string]oauthCachedToken{},
	}
}

// SetRecords gives the store the record store it binds to each plugin call.
// Without it, plugins that declare records get no ctx.records helper.
func (s *Store) SetRecords(r *records.Store) { s.records = r }

// Redactor returns the live atomic redactor holder maintained by this store.
func (s *Store) Redactor() *LiveRedactor {
	return s.redactor
}

// RefreshRedactor rebuilds the live redactor snapshot from all stored secrets
// and returns the snapshot it built. On failure the live snapshot is cleared
// so consumers fail closed instead of using a stale one, unless a newer
// snapshot was installed meanwhile or the build was canceled.
func (s *Store) RefreshRedactor(ctx context.Context) (*redact.Redactor, error) {
	return s.rebuildRedactor(ctx)
}

// buildRedactorFn builds a redactor over all stored secrets. It is a variable
// so tests can simulate transient build failures and concurrent snapshot
// installs; production code always uses buildRedactor. Tests that replace it
// must not use t.Parallel and must restore it before the test ends.
var buildRedactorFn = buildRedactor

// rebuildRedactor rebuilds the live redactor snapshot from all stored secrets
// without holding the store lock and returns the snapshot it built, retrying a
// bounded number of times when a compare-and-swap loses to a newer install.
// RefreshRedactor uses it because its caller wants the built snapshot
// returned; RuntimeConfig uses freshenRedactor instead, which needs no retry.
// A build error clears the snapshot only when it indicates the secret set
// itself is unreadable and the snapshot is still the one the build started
// from; a canceled or deadline-exceeded build keeps the previous snapshot and
// returns the context error, because a canceled read says nothing about
// whether the secrets are redactable.
func (s *Store) rebuildRedactor(ctx context.Context) (*redact.Redactor, error) {
	for attempt := 0; attempt < 3; attempt++ {
		prev := s.redactor.current.Load()
		r, err := buildRedactorFn(ctx, s.secrets)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			if s.redactor.current.CompareAndSwap(prev, nil) {
				// Fail closed: the snapshot is still the one this build
				// started from, so clear it rather than keep a stale one.
				return nil, err
			}
			// A newer snapshot was installed meanwhile; retry against the
			// newest state instead of failing on a transient error.
			continue
		}
		if s.redactor.current.CompareAndSwap(prev, r) {
			return r, nil
		}
		// A newer snapshot was installed while we built; retry against the
		// newest state rather than overwriting it with an older rebuild.
	}
	return nil, errors.New("plugins: redactor snapshot kept changing during rebuild")
}

// freshenRedactor rebuilds the live redactor snapshot from all stored secrets
// without holding the store lock, as a side effect only: the caller reads the
// live snapshot under the store lock afterwards. It makes a single build
// attempt, so a contention burst can start no retry herd. A compare-and-swap
// loss means a newer snapshot was installed meanwhile, which is success here.
// A build error fails the call only when its clear won (the secret set itself
// is unreadable and the snapshot was still the one the build started from) or
// when no snapshot is left; a canceled or deadline-exceeded build keeps the
// previous snapshot and reports the context error.
func (s *Store) freshenRedactor(ctx context.Context) error {
	prev := s.redactor.current.Load()
	r, err := buildRedactorFn(ctx, s.secrets)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if s.redactor.current.CompareAndSwap(prev, nil) {
			// Fail closed: the snapshot is still the one this build started
			// from, so clear it rather than keep a stale one.
			return err
		}
		// A newer snapshot was installed meanwhile; the call proceeds while
		// one is left, and fails closed if none is.
		if s.redactor.Snapshot() == nil {
			return err
		}
		return nil
	}
	if s.redactor.current.CompareAndSwap(prev, r) {
		return nil
	}
	// A newer snapshot was installed while we built; that is success here.
	// The caller reads the live snapshot under the lock and fails closed if
	// it is nil.
	if s.redactor.Snapshot() == nil {
		return errors.New("plugins: secret redaction snapshot is unavailable")
	}
	return nil
}

// buildRedactor builds a redactor over every stored secret value, or an empty one without a store.
func buildRedactor(ctx context.Context, sec *secrets.Store) (*redact.Redactor, error) {
	if sec == nil {
		return redact.New(nil)
	}
	rawValues, err := sec.AllValues(ctx)
	if err != nil {
		return nil, fmt.Errorf("load secret snapshot: %w", err)
	}
	values := make([]string, 0, len(rawValues))
	for _, v := range rawValues {
		if !utf8.Valid(v) || len(v) == 0 {
			return nil, ErrRedactionLimit
		}
		values = append(values, string(v))
	}
	r, err := redact.New(values)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRedactionLimit, err)
	}
	return r, nil
}

// commitWithRedactor runs write inside one transaction that also covers secret changes.
// A redactor covering the new secret set is built before commit, so a change that
// cannot be redacted is rolled back; the live snapshot is replaced only after commit.
func (s *Store) commitWithRedactor(ctx context.Context, write func(tx *sql.Tx, sec *secrets.Store) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin plugin change: %w", err)
	}
	defer tx.Rollback()
	var sec *secrets.Store
	if s.secrets != nil {
		sec = s.secrets.WithTx(tx)
	}
	if err := write(tx, sec); err != nil {
		return err
	}
	r, err := buildRedactor(ctx, sec)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plugin change: %w", err)
	}
	s.redactor.current.Store(r)
	return nil
}

// InstallBuiltIn validates front matter without running JS and records an immutable built-in plugin.
func (s *Store) InstallBuiltIn(ctx context.Context, source string) (Plugin, error) {
	return s.install(ctx, source, OriginBundled, nil)
}

// InstallBuiltInFiles is InstallBuiltIn for a bundled plugin that ships extra
// files, such as card templates.
func (s *Store) InstallBuiltInFiles(ctx context.Context, source string, files map[string][]byte) (Plugin, error) {
	return s.install(ctx, source, OriginBundled, files)
}

// install stores a plugin version and then makes sure a feature plugin has
// its one hidden instance. The instance work runs after installRecord
// returns, because installRecord holds the store lock while it writes.
func (s *Store) install(ctx context.Context, source string, origin string, files map[string][]byte) (Plugin, error) {
	p, err := s.installRecord(ctx, source, origin, files)
	if err != nil {
		return Plugin{}, err
	}
	if err := s.ensureFeatureInstance(ctx, &p.Meta); err != nil {
		return Plugin{}, err
	}
	return p, nil
}

// ensureFeatureInstance keeps the one hidden instance of a feature plugin:
// it adopts a single existing instance (so grants and records survive the
// introduction of feature plugins) and creates the implicit instance when
// the plugin has none. Account plugins are untouched.
func (s *Store) ensureFeatureInstance(ctx context.Context, meta *pluginmeta.Metadata) error {
	if !meta.Feature() {
		return nil
	}
	all, err := s.ListInstances(ctx)
	if err != nil {
		return err
	}
	for _, in := range all {
		if in.PluginID == meta.ID {
			return nil // adopted; extra legacy instances are left for the owner to remove
		}
	}
	_, err = s.createInstance(ctx, CreateInstanceInput{
		ID: meta.ID, PluginID: meta.ID, PluginVersion: meta.Version, Name: meta.Name,
		Enabled: true, Deletable: false, ApprovePermissions: true,
	}, true)
	if errors.Is(err, ErrConflict) {
		return nil // created concurrently; the row is there
	}
	return err
}

// installRecord parses front matter without running JS and stores an immutable plugin record.
func (s *Store) installRecord(ctx context.Context, source string, origin string, files map[string][]byte) (Plugin, error) {
	builtIn := origin != OriginUser
	meta, err := pluginmeta.Parse(strings.NewReader(source))
	if err != nil {
		return Plugin{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := checkCardFiles(meta, files); err != nil {
		return Plugin{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := checkModuleFiles(meta, files, origin); err != nil {
		return Plugin{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	digest := sha256.Sum256([]byte(source))
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return Plugin{}, fmt.Errorf("encode plugin metadata: %w", err)
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.refused[meta.ID] {
		return Plugin{}, fmt.Errorf("%w: the plugin id %q is retired and cannot be installed", ErrConflict, meta.ID)
	}
	if err := s.checkOrigin(ctx, meta, origin); err != nil {
		return Plugin{}, err
	}
	var existingDigest []byte
	var existingCreated, existingOrigin string
	err = s.db.QueryRowContext(ctx, `SELECT p.digest, p.created_at, coalesce(o.origin, '') FROM plugins p
		LEFT JOIN plugin_origins o ON o.plugin_id = p.id AND o.version = p.version
		WHERE p.id = ? AND p.version = ?`,
		meta.ID, meta.Version).Scan(&existingDigest, &existingCreated, &existingOrigin)
	if err == nil {
		if !bytes.Equal(existingDigest, digest[:]) {
			return Plugin{}, fmt.Errorf("%w: plugin %s@%s already installed with different digest", ErrConflict, meta.ID, meta.Version)
		}
		created, _ := time.Parse(time.RFC3339Nano, existingCreated)
		if err := s.seedPluginSkill(ctx, meta); err != nil {
			return Plugin{}, err
		}
		return Plugin{
			ID: meta.ID, Version: meta.Version, Adapter: meta.Adapter, Digest: digest,
			Source: source, Meta: *meta, BuiltIn: builtIn, Origin: existingOrigin, CreatedAt: created,
		}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Plugin{}, fmt.Errorf("check existing plugin: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Plugin{}, fmt.Errorf("store plugin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		meta.ID, meta.Version, meta.Adapter, digest[:], source, string(metaJSON), builtIn, nowStr); err != nil {
		return Plugin{}, fmt.Errorf("store plugin: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_origins(plugin_id, version, origin) VALUES (?, ?, ?)`,
		meta.ID, meta.Version, origin); err != nil {
		return Plugin{}, fmt.Errorf("store plugin origin: %w", err)
	}
	for name, b := range files {
		sum := sha256.Sum256(b)
		if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_files(plugin_id, version, name, sha256, content) VALUES (?, ?, ?, ?, ?)`,
			meta.ID, meta.Version, name, sum[:], b); err != nil {
			return Plugin{}, fmt.Errorf("store plugin file: %w", err)
		}
	}
	if err := recordEvent(ctx, tx, meta.ID, meta.Version, digest[:], "installed", builtIn); err != nil {
		return Plugin{}, err
	}
	if err := tx.Commit(); err != nil {
		return Plugin{}, fmt.Errorf("store plugin: %w", err)
	}
	if err := s.seedPluginSkill(ctx, meta); err != nil {
		return Plugin{}, err
	}
	return Plugin{
		ID: meta.ID, Version: meta.Version, Adapter: meta.Adapter, Digest: digest,
		Source: source, Meta: *meta, BuiltIn: builtIn, Origin: origin, CreatedAt: now,
	}, nil
}

// seedPluginSkill seeds a built-in plugin's core skill while keeping user preferences.
func (s *Store) seedPluginSkill(ctx context.Context, meta *pluginmeta.Metadata) error {
	if s.skills == nil || strings.TrimSpace(meta.Skill) == "" {
		return nil
	}
	return s.skills.SeedBundle(ctx, []skills.CoreSkill{{
		ID:      meta.ID,
		Version: meta.Version,
		Text:    meta.Skill,
	}})
}

// GetPlugin loads one stored plugin version and its parsed manifest.
func (s *Store) GetPlugin(ctx context.Context, id, version string) (Plugin, error) {
	var p Plugin
	var digest []byte
	var metaJSON, created string
	err := s.db.QueryRowContext(ctx, `SELECT p.id, p.version, p.adapter, p.digest, p.source, p.metadata_json, p.built_in, coalesce(o.origin, ''), p.created_at
		FROM plugins p LEFT JOIN plugin_origins o ON o.plugin_id = p.id AND o.version = p.version
		WHERE p.id = ? AND p.version = ?`, id, version).
		Scan(&p.ID, &p.Version, &p.Adapter, &digest, &p.Source, &metaJSON, &p.BuiltIn, &p.Origin, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Plugin{}, ErrNotFound
	}
	if err != nil {
		return Plugin{}, fmt.Errorf("read plugin: %w", err)
	}
	if len(digest) != sha256.Size || sha256.Sum256([]byte(p.Source)) != [32]byte(digest) {
		return Plugin{}, fmt.Errorf("%w: plugin digest mismatch", ErrConflict)
	}
	copy(p.Digest[:], digest)
	if err := json.Unmarshal([]byte(metaJSON), &p.Meta); err != nil {
		return Plugin{}, fmt.Errorf("decode plugin metadata: %w", err)
	}
	p.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Plugin{}, fmt.Errorf("parse plugin creation time: %w", err)
	}
	return p, nil
}

// CreateInstance validates settings against the plugin schema, isolates secrets, and saves the instance.
func (s *Store) CreateInstance(ctx context.Context, in CreateInstanceInput) (Instance, error) {
	return s.createInstance(ctx, in, false)
}

// createInstance creates an instance. allowFeature is true only for the
// core's own implicit instance of a feature plugin; user-facing creation
// refuses feature plugins, which have no accounts.
func (s *Store) createInstance(ctx context.Context, in CreateInstanceInput, allowFeature bool) (Instance, error) {
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 128 || !utf8.ValidString(in.Name) {
		return Instance{}, fmt.Errorf("%w: invalid instance name", ErrInvalid)
	}
	instanceID := strings.TrimSpace(in.ID)
	if instanceID == "" {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return Instance{}, fmt.Errorf("generate instance ID: %w", err)
		}
		instanceID = hex.EncodeToString(raw)
	} else if !records.ValidInstanceID(instanceID) {
		return Instance{}, fmt.Errorf("%w: invalid instance ID", ErrInvalid)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	plugin, err := s.GetPlugin(ctx, in.PluginID, in.PluginVersion)
	if err != nil {
		return Instance{}, err
	}
	if plugin.Meta.Feature() && !allowFeature {
		return Instance{}, fmt.Errorf("%w: %s is a feature plugin; it is installed once and has no accounts", ErrConflict, plugin.ID)
	}
	if err := plugin.Meta.ValidateSettings(in.Settings); err != nil {
		return Instance{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	access, err := resolveAccess(plugin.Adapter, in.Access)
	if err != nil {
		return Instance{}, err
	}

	nonSecret, secretUpdates := splitSettings(plugin.Meta, in.Settings)
	if err := s.validateCandidateSecrets(ctx, instanceID, secretUpdates, nil); err != nil {
		return Instance{}, err
	}
	settingsJSON, err := json.Marshal(nonSecret)
	if err != nil {
		return Instance{}, fmt.Errorf("encode instance settings: %w", err)
	}

	approvedDigest := make([]byte, sha256.Size)
	if in.ApprovePermissions {
		copy(approvedDigest, plugin.Digest[:])
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	err = s.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_instances
			(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest,
			 approved_http_insecure, approved_private_net, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			instanceID, plugin.ID, plugin.Version, in.Name, in.Enabled, in.Deletable,
			string(settingsJSON), approvedDigest, in.ApproveHTTPInsecure, in.ApprovePrivateNet, nowStr, nowStr); err != nil {
			return fmt.Errorf("create plugin instance: %w", err)
		}
		if access != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO instance_access(instance_id, level, updated_at) VALUES (?, ?, ?)`,
				instanceID, access, nowStr); err != nil {
				return fmt.Errorf("store access level: %w", err)
			}
		}
		for name, val := range secretUpdates {
			if err := sec.Set(ctx, secretScope(instanceID), name, []byte(val)); err != nil {
				return fmt.Errorf("store plugin secret: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Instance{}, err
	}
	return s.getInstanceLocked(ctx, instanceID)
}

// UpdateSettings updates non-secret settings, rotates/clears write-only secrets, and refreshes redaction.
// Omitted secret settings preserve their previously stored encrypted values.
func (s *Store) UpdateSettings(ctx context.Context, instanceID string, settings map[string]any, clearSecrets []string,
	approveHTTPInsecure, approvePrivateNet *bool) (Instance, error) {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return Instance{}, err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()

	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return Instance{}, err
	}
	plugin, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return Instance{}, err
	}

	secretSet := secretSettingNames(plugin.Meta)
	clearMap := make(map[string]bool, len(clearSecrets))
	for _, name := range clearSecrets {
		if !secretSet[name] {
			return Instance{}, fmt.Errorf("%w: unknown secret setting %q", ErrInvalid, name)
		}
		clearMap[name] = true
	}

	// Build complete validation map combining supplied values with existing stored secrets
	// (except cleared ones) so ValidateSettings enforces required secret presence accurately.
	// Only declared secrets take part: an instance-scoped secret behind a header
	// binding (see headers.go) is not a setting and must not fail the schema check.
	declared := declaredSettingNames(plugin.Meta)
	merged := make(map[string]any, len(settings)+len(inst.ConfiguredSecrets))
	for k, v := range settings {
		merged[k] = v
	}
	for _, name := range inst.ConfiguredSecrets {
		if clearMap[name] || !declared[name] {
			continue
		}
		if _, supplied := merged[name]; !supplied && s.secrets != nil {
			raw, err := s.secrets.Get(ctx, secretScope(instanceID), name)
			if err != nil {
				return Instance{}, fmt.Errorf("read existing secret: %w", err)
			}
			merged[name] = string(raw)
		}
	}
	if err := plugin.Meta.ValidateSettings(merged); err != nil {
		return Instance{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	nonSecret, secretUpdates := splitSettings(plugin.Meta, settings)
	if err := s.validateCandidateSecrets(ctx, instanceID, secretUpdates, clearMap); err != nil {
		return Instance{}, err
	}
	// Stored values the schema does not declare are kept. Only host code saves them (for example the
	// SFTP host-key pin an owner approval writes), and ValidateSettings already refuses such names as input.
	for key, value := range inst.Settings {
		if !declared[key] {
			nonSecret[key] = value
		}
	}

	settingsJSON, err := json.Marshal(nonSecret)
	if err != nil {
		return Instance{}, fmt.Errorf("encode instance settings: %w", err)
	}
	httpInsecure := inst.ApprovedHTTPInsecure
	if approveHTTPInsecure != nil {
		httpInsecure = *approveHTTPInsecure
	}
	privateNet := inst.ApprovedPrivateNet
	if approvePrivateNet != nil {
		privateNet = *approvePrivateNet
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	err = s.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
		if _, err := tx.ExecContext(ctx, `UPDATE plugin_instances
			SET settings_json = ?, approved_http_insecure = ?, approved_private_net = ?, updated_at = ?
			WHERE id = ?`, string(settingsJSON), httpInsecure, privateNet, nowStr, instanceID); err != nil {
			return fmt.Errorf("update plugin instance: %w", err)
		}
		for name := range clearMap {
			if sec == nil {
				continue
			}
			if err := sec.Delete(ctx, secretScope(instanceID), name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return fmt.Errorf("delete plugin secret: %w", err)
			}
		}
		for name, val := range secretUpdates {
			if err := sec.Set(ctx, secretScope(instanceID), name, []byte(val)); err != nil {
				return fmt.Errorf("rotate plugin secret: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Instance{}, err
	}
	return s.getInstanceLocked(ctx, instanceID)
}

// SetEnabled enables or disables an instance without deleting it.
func (s *Store) SetEnabled(ctx context.Context, instanceID string, enabled bool) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE plugin_instances SET enabled = ?, updated_at = ? WHERE id = ?`,
		enabled, nowStr, instanceID)
	if err != nil {
		return fmt.Errorf("set instance enabled: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// SetName changes an instance's display name. The id, which tool names and
// stored secrets are keyed by, never changes.
func (s *Store) SetName(ctx context.Context, instanceID, name string) error {
	if strings.TrimSpace(name) == "" || len(name) > 100 {
		return fmt.Errorf("%w: name", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE plugin_instances SET name = ?, updated_at = ? WHERE id = ?`,
		name, time.Now().UTC().Format(time.RFC3339Nano), instanceID)
	if err != nil {
		return fmt.Errorf("set instance name: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrNotFound
	}
	return nil
}

// resolveAccess checks a requested access level against the adapter. An empty
// request selects the adapter's least access; adapters without levels accept
// only an empty request.
func resolveAccess(adapter, level string) (string, error) {
	if len(pluginmeta.AccessLevels(adapter)) == 0 {
		if level != "" {
			return "", fmt.Errorf("%w: %s plugins have no access levels", ErrInvalid, adapter)
		}
		return "", nil
	}
	if level == "" {
		return pluginmeta.DefaultAccess(adapter), nil
	}
	if !pluginmeta.ValidAccess(adapter, level) {
		return "", fmt.Errorf("%w: unknown access level", ErrInvalid)
	}
	return level, nil
}

// SetAccess changes an instance's access level. The caller must then bring the
// instance's exposed tools in line with the new level (see the adapter's
// Sync); lowering access takes effect for calls only once that has happened,
// although adapters also re-check the level on every call.
func (s *Store) SetAccess(ctx context.Context, instanceID, level string) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return err
	}
	plugin, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return err
	}
	if len(pluginmeta.AccessLevels(plugin.Adapter)) == 0 || !pluginmeta.ValidAccess(plugin.Adapter, level) {
		return fmt.Errorf("%w: unknown access level", ErrInvalid)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO instance_access(instance_id, level, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET level = excluded.level, updated_at = excluded.updated_at`,
		instanceID, level, nowStr); err != nil {
		return fmt.Errorf("set access level: %w", err)
	}
	return nil
}

// Health is the stored result of an instance's latest connection check.
type Health struct {
	// State is "ok" or "error".
	State string
	// Detail is a short, already redacted reason shown next to an error.
	Detail string
	// CheckedAt is when the check ran (RFC 3339, UTC).
	CheckedAt string
}

// SetHealth stores the result of a connection check, replacing the previous
// one. It lets the settings page show when the instance was last checked even
// after a restart. Detail is cut to 500 bytes to fit the table.
func (s *Store) SetHealth(ctx context.Context, instanceID, state, detail string) error {
	if state != "ok" && state != "error" {
		return fmt.Errorf("%w: unknown health state", ErrInvalid)
	}
	if len(detail) > 500 {
		detail = strings.ToValidUTF8(detail[:500], "")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO instance_health(instance_id, state, detail, checked_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET state = excluded.state, detail = excluded.detail, checked_at = excluded.checked_at`,
		instanceID, state, detail, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("store health: %w", err)
	}
	return nil
}

// GetHealth returns the stored result of the latest check, and false when the
// instance has never been checked.
func (s *Store) GetHealth(ctx context.Context, instanceID string) (Health, bool, error) {
	var h Health
	err := s.db.QueryRowContext(ctx, `SELECT state, detail, checked_at FROM instance_health WHERE instance_id = ?`, instanceID).
		Scan(&h.State, &h.Detail, &h.CheckedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Health{}, false, nil
	}
	if err != nil {
		return Health{}, false, fmt.Errorf("read health: %w", err)
	}
	return h, true, nil
}

// ClearHealth removes a prior check when it no longer describes the account's current state.
func (s *Store) ClearHealth(ctx context.Context, instanceID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM instance_health WHERE instance_id = ?`, instanceID); err != nil {
		return fmt.Errorf("clear instance health: %w", err)
	}
	return nil
}

// ApproveInstance marks the instance's current plugin digest and network flags as user-approved.
func (s *Store) ApproveInstance(ctx context.Context, instanceID string, httpInsecure, privateNet bool) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return err
	}
	plugin, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return err
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `UPDATE plugin_instances
		SET approved_digest = ?, approved_http_insecure = ?, approved_private_net = ?, updated_at = ?
		WHERE id = ?`, plugin.Digest[:], httpInsecure, privateNet, nowStr, instanceID)
	if err != nil {
		return fmt.Errorf("approve plugin instance: %w", err)
	}
	return nil
}

// UpgradeInstances moves instances of a plugin from older versions to
// the given version. The plugin's upgrade rules migrate the saved settings. An
// instance moves by itself only when the new version asks for no permission
// beyond the old one, so the user's earlier approval still covers it; the
// approval is then re-pinned to the new digest. An instance whose new version
// asks for more stays on its old version until the user approves it through
// ApplyUpgrade.
func (s *Store) UpgradeInstances(ctx context.Context, pluginID, version string) error {
	release, err := s.acquireAuthorizationIdentity(ctx, "plugin:"+pluginID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	target, err := s.GetPlugin(ctx, pluginID, version)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM plugin_instances WHERE plugin_id = ? AND plugin_version <> ?`, pluginID, version)
	if err != nil {
		return fmt.Errorf("list instances to upgrade: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("read instance: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		inst, err := s.getInstanceLocked(ctx, id)
		if err != nil {
			return err
		}
		plan, err := s.planUpgrade(ctx, inst, target)
		if err != nil || len(plan.additions) > 0 {
			continue
		}
		if err := s.moveInstance(ctx, inst, target, plan.settings, inst.ApprovedDigest == inst.PluginDigest); err != nil {
			return err
		}
	}
	return nil
}

// errNoUpgradePath means the instance has no newer version of the same origin to move to.
var errNoUpgradePath = fmt.Errorf("%w: no upgrade path", ErrConflict)

// upgradePlan is what an upgrade would do: the migrated settings and the new
// permissions the user would have to accept.
type upgradePlan struct {
	settings  map[string]any
	additions []string
}

// planUpgrade checks that inst can move to target and works out the result.
// Official and user-added plugins both upgrade, but only within their own
// origin; secrets must keep their names (rules cannot touch them), and the
// migrated settings must be valid for the new version.
func (s *Store) planUpgrade(ctx context.Context, inst Instance, target Plugin) (upgradePlan, error) {
	old, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return upgradePlan{}, err
	}
	if old.BuiltIn != target.BuiltIn || target.ID != old.ID || pluginmeta.CompareVersions(target.Version, old.Version) <= 0 {
		return upgradePlan{}, errNoUpgradePath
	}
	if target.Meta.Adapter != old.Meta.Adapter || target.Meta.Backend != old.Meta.Backend {
		return upgradePlan{}, fmt.Errorf("%w: the new version changes the plugin's adapter or backend", ErrConflict)
	}
	newSecrets := secretSettingNames(target.Meta)
	for name := range secretSettingNames(old.Meta) {
		if !newSecrets[name] {
			return upgradePlan{}, fmt.Errorf("%w: the new version drops the secret %q", ErrConflict, name)
		}
	}
	settings := target.Meta.Migrate(old.Version, inst.Settings)
	if err := target.Meta.ValidateStoredSettings(settings); err != nil {
		return upgradePlan{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	additions := pluginmeta.PermissionAdditions(old.Meta.Permissions, target.Meta.Permissions)
	additions = append(additions, pluginmeta.DeclarationAdditions(old.Meta, target.Meta)...)
	if !old.Meta.Attachments && target.Meta.Attachments {
		additions = append(additions, "send file attachments")
	}
	if !old.Meta.CalendarMail && target.Meta.CalendarMail {
		additions = append(additions, "send calendar invitations by email")
	}
	// Letting the agent search a field that was private before is a new
	// permission, so it waits for the user's approval like any other.
	newly, _ := pluginmeta.RecordChanges(old.Meta.Records, target.Meta.Records)
	for _, f := range newly {
		additions = append(additions, "let the agent search "+string(f))
	}
	// Browser sign-in is a capability of its own: a version that adds or
	// changes the OAuth declaration asks for something the earlier approval
	// did not cover, so it waits like any other addition.
	if pluginmeta.OAuthAddition(old.Meta.OAuth, target.Meta.OAuth) {
		additions = append(additions, "sign in to a service through your browser")
	}
	// A required secret setting the instance does not hold would leave it
	// unable to run after the move, so the move waits for the owner's review
	// instead of bricking the instance silently.
	if s.secrets != nil {
		refs, err := s.secrets.ListRefs(ctx, secretScope(inst.ID))
		if err != nil {
			return upgradePlan{}, fmt.Errorf("list instance secrets: %w", err)
		}
		have := map[string]bool{}
		for _, r := range refs {
			have[r.Name] = true
		}
		for _, st := range target.Meta.Settings {
			if st.Type == "secret" && st.Required && !have[st.Name] {
				additions = append(additions, "fill in the required secret "+st.Name)
			}
		}
	}
	return upgradePlan{settings: settings, additions: additions}, nil
}

// moveInstance saves the new version and settings. When approve is true the
// approval is pinned to the new digest; otherwise it is left as it was, which
// keeps an unapproved instance unapproved.
func (s *Store) moveInstance(ctx context.Context, inst Instance, target Plugin, settings map[string]any, approve bool) error {
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encode instance settings: %w", err)
	}
	digest := inst.ApprovedDigest[:]
	if approve {
		digest = target.Digest[:]
	}
	old, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return err
	}
	// The version change and the record clean-up commit together, so records
	// never stay behind under a schema that no longer describes them.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("upgrade instance: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_instances SET plugin_version = ?, settings_json = ?, approved_digest = ?, updated_at = ? WHERE id = ?`,
		target.Version, string(settingsJSON), digest, time.Now().UTC().Format(time.RFC3339Nano), inst.ID); err != nil {
		return fmt.Errorf("upgrade instance: %w", err)
	}
	if err := records.ReconcileTx(ctx, tx, inst.ID, old.Meta.Records, target.Meta.Records); err != nil {
		return err
	}
	return tx.Commit()
}

// PendingUpgrade describes a newer version that an instance has not
// moved to yet because it asks for more permissions.
type PendingUpgrade struct {
	Version   string
	Current   string   // the version the instance is pinned to now
	Additions []string // plain-language list of what the new version adds
	// Blocked is set when a newer version exists but the instance cannot move
	// to it (for example its saved settings do not fit). It says why, so the
	// problem is shown instead of the instance silently staying behind.
	Blocked string
}

// PendingUpgrade returns the waiting upgrade of an instance, or nil when it is
// current or cannot upgrade.
func (s *Store) PendingUpgrade(ctx context.Context, instanceID string) (*PendingUpgrade, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	target, err := s.Latest(ctx, inst.PluginID)
	if err != nil || target.Version == inst.PluginVersion {
		return nil, nil
	}
	plan, err := s.planUpgrade(ctx, inst, target)
	if errors.Is(err, errNoUpgradePath) {
		// A newer version that the instance cannot move to is still shown, with
		// the reason, so an instance never stays behind without a visible sign.
		if pluginmeta.CompareVersions(target.Version, inst.PluginVersion) > 0 {
			return &PendingUpgrade{Version: target.Version, Current: inst.PluginVersion, Blocked: "this plugin version cannot be updated automatically"}, nil
		}
		return nil, nil
	}
	if err != nil {
		return &PendingUpgrade{Version: target.Version, Current: inst.PluginVersion, Blocked: err.Error()}, nil
	}
	return &PendingUpgrade{Version: target.Version, Current: inst.PluginVersion, Additions: plan.additions}, nil
}

// ApplyUpgrade moves an instance to the latest version after the user
// accepted what it adds. The caller must have shown PendingUpgrade first and
// passes the version it showed as expectedVersion; when that version is not
// the current target any more (another tab applied or withdrew the update,
// or a newer one appeared), the apply is refused so the approval never pins
// to a plan the user did not see. An empty expectedVersion applies without
// the pin. The approval is pinned to the new digest.
func (s *Store) ApplyUpgrade(ctx context.Context, instanceID, expectedVersion string) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return err
	}
	target, err := s.Latest(ctx, inst.PluginID)
	if err != nil {
		return err
	}
	if expectedVersion != "" && target.Version != expectedVersion {
		return fmt.Errorf("%w: the waiting update is now version %s, not the version %s that was reviewed; review it again", ErrConflict, target.Version, expectedVersion)
	}
	plan, err := s.planUpgrade(ctx, inst, target)
	if err != nil {
		return err
	}
	return s.moveInstance(ctx, inst, target, plan.settings, true)
}

// DeleteInstance deletes a deletable instance and removes its encrypted secrets.
func (s *Store) DeleteInstance(ctx context.Context, instanceID string) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return err
	}
	if !inst.Deletable {
		return fmt.Errorf("%w: instance %q cannot be deleted", ErrConflict, instanceID)
	}
	var refs []secrets.Ref
	if s.secrets != nil {
		if refs, err = s.secrets.ListRefs(ctx, secretScope(instanceID)); err != nil {
			return err
		}
	}
	err = s.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_instances WHERE id = ?`, instanceID); err != nil {
			// A model role or worker model still references the instance.
			return fmt.Errorf("%w: instance %q is still in use: %v", ErrConflict, instanceID, err)
		}
		if _, err := records.PurgeTx(ctx, tx, instanceID); err != nil {
			return err
		}
		if err := mailindex.PurgeInstanceTx(ctx, tx, instanceID); err != nil {
			return err
		}
		for _, ref := range refs {
			if err := sec.Delete(ctx, ref.Scope, ref.Name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return err
			}
		}
		return nil
	})
	return err
}

// GetInstance returns one instance without exposing secret values.
func (s *Store) GetInstance(ctx context.Context, instanceID string) (Instance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getInstanceLocked(ctx, instanceID)
}

// getInstanceLocked reads one plugin instance and its secret-setting names under s.mu.
func (s *Store) getInstanceLocked(ctx context.Context, instanceID string) (Instance, error) {
	var inst Instance
	var settingsJSON, created, updated string
	var approvedDigest, pluginDigest []byte
	err := s.db.QueryRowContext(ctx, `SELECT i.id, i.plugin_id, i.plugin_version, i.name,
		(i.enabled AND coalesce((SELECT ps.enabled FROM plugin_state ps WHERE ps.plugin_id = i.plugin_id), 1)),
		i.deletable,
		i.settings_json, i.approved_digest, p.digest, i.approved_http_insecure, i.approved_private_net,
		i.created_at, i.updated_at
		FROM plugin_instances i
		JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE i.id = ?`, instanceID).
		Scan(&inst.ID, &inst.PluginID, &inst.PluginVersion, &inst.Name, &inst.Enabled, &inst.Deletable,
			&settingsJSON, &approvedDigest, &pluginDigest, &inst.ApprovedHTTPInsecure, &inst.ApprovedPrivateNet,
			&created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Instance{}, ErrNotFound
	}
	if err != nil {
		return Instance{}, fmt.Errorf("read plugin instance: %w", err)
	}
	if len(approvedDigest) == sha256.Size {
		copy(inst.ApprovedDigest[:], approvedDigest)
	}
	if len(pluginDigest) == sha256.Size {
		copy(inst.PluginDigest[:], pluginDigest)
	}
	inst.Settings = make(map[string]any)
	if err := json.Unmarshal([]byte(settingsJSON), &inst.Settings); err != nil {
		return Instance{}, fmt.Errorf("decode instance settings: %w", err)
	}
	inst.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Instance{}, err
	}
	inst.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Instance{}, err
	}
	if s.secrets != nil {
		refs, err := s.secrets.ListRefs(ctx, secretScope(instanceID))
		if err != nil {
			return Instance{}, err
		}
		for _, ref := range refs {
			inst.ConfiguredSecrets = append(inst.ConfiguredSecrets, ref.Name)
		}
	}
	return s.loadAccess(ctx, inst)
}

// loadAccess fills in the instance's access level. Only the adapter's levels
// are accepted; a missing or unrecognised stored value reads as the least
// access, so corrupt data can never widen what an instance may do.
func (s *Store) loadAccess(ctx context.Context, inst Instance) (Instance, error) {
	var adapter string
	if err := s.db.QueryRowContext(ctx, `SELECT adapter FROM plugins WHERE id = ? AND version = ?`,
		inst.PluginID, inst.PluginVersion).Scan(&adapter); err != nil {
		return Instance{}, fmt.Errorf("read plugin adapter: %w", err)
	}
	if len(pluginmeta.AccessLevels(adapter)) == 0 {
		return inst, nil
	}
	inst.Access = pluginmeta.DefaultAccess(adapter)
	var level string
	err := s.db.QueryRowContext(ctx, `SELECT level FROM instance_access WHERE instance_id = ?`, inst.ID).Scan(&level)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Instance{}, fmt.Errorf("read access level: %w", err)
	}
	if err == nil && pluginmeta.ValidAccess(adapter, level) {
		inst.Access = level
	}
	return inst, nil
}

// ListInstances returns all configured plugin instances ordered by ID.
func (s *Store) ListInstances(ctx context.Context) ([]Instance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM plugin_instances ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list plugin instances: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	instances := make([]Instance, 0, len(ids))
	for _, id := range ids {
		inst, err := s.getInstanceLocked(ctx, id)
		if err != nil {
			return nil, err
		}
		instances = append(instances, inst)
	}
	return instances, nil
}

// errRuntimeConfigRetry means the instance changed while its runtime config
// was being built, so the refreshed access token may belong to an earlier
// configuration; the caller rebuilds once with fresh state.
var errRuntimeConfigRetry = errors.New("plugins: instance changed while building runtime config")

// RuntimeConfig builds a validated, permission-checked pluginrt.Call template for an enabled, approved instance.
// It never holds the store mutex across network I/O or the redactor rebuild:
// the OAuth token refresh runs first without the lock, and the lock is only
// taken for the final consistent read, so one slow account cannot stall other
// plugin operations. If the instance changes while the refresh runs, the
// build retries once with fresh state.
func (s *Store) RuntimeConfig(ctx context.Context, instanceID string) (pluginrt.Call, map[string]any, error) {
	call, settings, err := s.runtimeConfigOnce(ctx, instanceID)
	if errors.Is(err, errRuntimeConfigRetry) {
		call, settings, err = s.runtimeConfigOnce(ctx, instanceID)
	}
	if errors.Is(err, errRuntimeConfigRetry) {
		return pluginrt.Call{}, nil, fmt.Errorf("%w: the instance kept changing during the build", ErrConflict)
	}
	return call, settings, err
}

// runtimeConfigOnce builds the call in two phases. Phase one reads the
// instance and refreshes its OAuth token and the redactor snapshot without
// the store lock. Phase two takes the store lock briefly, re-reads the
// instance and the plugin and assembles the call only from state read under
// the lock. Just two things carry over from phase one: the OAuth access
// token, used solely while the refresh token it was derived from is still the
// stored one, and the redactor snapshot, which phase two reads live. Secret
// values are re-read fresh under the lock rather than compared. It returns
// errRuntimeConfigRetry when the instance or plugin changed between the phases.
func (s *Store) runtimeConfigOnce(ctx context.Context, instanceID string) (pluginrt.Call, map[string]any, error) {
	// Phase 1: no store lock is held across this slow work.
	inst, err := s.GetInstance(ctx, instanceID)
	if err != nil {
		return pluginrt.Call{}, nil, err
	}
	if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
		return pluginrt.Call{}, nil, ErrUnapproved
	}
	plugin, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return pluginrt.Call{}, nil, err
	}

	// OAuth broker: refresh the access token outside the store lock, so a
	// slow or hanging provider endpoint stalls only this call.
	var access string
	var tokenHash [sha256.Size]byte
	if plugin.Meta.OAuth != nil {
		dests, err := s.approvedDestinations(inst, plugin)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		access, tokenHash, err = s.ensureOAuthToken(ctx, inst, plugin, dests)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
	}

	// Freshen the redactor snapshot without the store lock. A single build
	// attempt per call: a compare-and-swap loss is success here because phase
	// two reads the live snapshot under the lock anyway, so a contention burst
	// can neither fail a call whose snapshot is current nor start a retry herd.
	if err := s.freshenRedactor(ctx); err != nil {
		return pluginrt.Call{}, nil, err
	}

	// Phase 2: take the store lock briefly and re-read everything, so the
	// call is assembled from one consistent state; no network I/O happens
	// under this lock.
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return pluginrt.Call{}, nil, err
	}
	if !current.Enabled || current.ApprovedDigest != current.PluginDigest {
		return pluginrt.Call{}, nil, ErrUnapproved
	}
	// The plugin identity, version, approval flags, settings and secret names
	// the phase-one refresh depended on must be unchanged, otherwise the
	// build retries with fresh state. Secret values are deliberately not
	// compared: phase two re-reads them fresh under the lock, and the only
	// value carried over is the OAuth access token, gated by the
	// refresh-token hash below.
	if current.PluginID != inst.PluginID ||
		current.PluginVersion != inst.PluginVersion ||
		current.PluginDigest != plugin.Digest ||
		current.ApprovedHTTPInsecure != inst.ApprovedHTTPInsecure ||
		current.ApprovedPrivateNet != inst.ApprovedPrivateNet ||
		!reflect.DeepEqual(current.Settings, inst.Settings) ||
		!slices.Equal(current.ConfiguredSecrets, inst.ConfiguredSecrets) {
		return pluginrt.Call{}, nil, errRuntimeConfigRetry
	}
	inst = current
	// Re-read the plugin under the lock so the call's code and metadata come
	// from the same consistent read as the instance. Plugin rows are
	// immutable, so this is the row phase one read unless the instance was
	// deleted and recreated meanwhile, which the comparison above catches.
	plugin, err = s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return pluginrt.Call{}, nil, err
	}

	// Decrypt secrets for Go-side binding injection and fail-closed redaction.
	secretMap := make(map[string]string)
	if s.secrets != nil {
		refs, err := s.secrets.ListRefs(ctx, secretScope(instanceID))
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		for _, ref := range refs {
			raw, err := s.secrets.Get(ctx, ref.Scope, ref.Name)
			if err != nil {
				return pluginrt.Call{}, nil, fmt.Errorf("read runtime secret: %w", err)
			}
			secretMap[ref.Name] = string(raw)
		}
	}

	// The phase-one access token is used only while the refresh token it was
	// derived from is still the stored one, so a reconnected account never
	// receives the previous account's token.
	if plugin.Meta.OAuth != nil && sha256.Sum256([]byte(secretMap[plugin.Meta.OAuth.RefreshTokenSetting])) != tokenHash {
		return pluginrt.Call{}, nil, errRuntimeConfigRetry
	}

	// Build complete settings map for plugin validation without exposing non-raw secrets to JS.
	// Only declared settings are validated. A stored value the schema does not declare (see UpdateSettings)
	// is passed on unchanged, because host backends read it, but it is never checked as input.
	declared := declaredSettingNames(plugin.Meta)
	fullValidation := make(map[string]any, len(inst.Settings)+len(secretMap))
	jsSettings := make(map[string]any, len(inst.Settings))
	for k, v := range inst.Settings {
		jsSettings[k] = v
		if declared[k] {
			fullValidation[k] = v
		}
	}
	for k, v := range secretMap {
		// Only declared secrets take part in settings validation; an
		// instance-scoped secret behind a header binding (see headers.go) is
		// not a setting and must not fail the schema check.
		if declared[k] {
			fullValidation[k] = v
		}
	}
	for _, name := range plugin.Meta.Permissions.RawSecrets {
		if v, ok := secretMap[name]; ok {
			jsSettings[name] = v
		}
	}
	if err := plugin.Meta.ValidateSettings(fullValidation); err != nil {
		return pluginrt.Call{}, nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	dests := make([]pluginrt.ApprovedDestination, 0, len(plugin.Meta.Permissions.Destinations))
	for _, d := range plugin.Meta.Permissions.Destinations {
		ad, err := resolveDestination(d, inst.Settings, inst.ApprovedHTTPInsecure, inst.ApprovedPrivateNet)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		dests = append(dests, ad)
	}
	bindings := make([]pluginrt.SecretBinding, 0, len(plugin.Meta.Permissions.SecretBindings))
	for _, b := range plugin.Meta.Permissions.SecretBindings {
		ad, err := resolveDestination(b.Destination, inst.Settings, inst.ApprovedHTTPInsecure, inst.ApprovedPrivateNet)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		bindings = append(bindings, pluginrt.SecretBinding{
			Setting: b.Setting, Scheme: ad.Scheme, Hostname: ad.Hostname, Port: ad.Port, Header: b.Header,
		})
	}
	// Header bindings resolve extra secret-carrying headers from the instance's
	// own configuration at call time: each entry that names a secret becomes a
	// binding to the declared destination, so the runtime injects the secret
	// only into that header and only towards that destination.
	for _, hb := range plugin.Meta.Permissions.HeaderBindings {
		ad, err := resolveDestination(hb.Destination, inst.Settings, inst.ApprovedHTTPInsecure, inst.ApprovedPrivateNet)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		raw, _ := inst.Settings[hb.FromSetting].(string)
		entries, err := ParseHeaderEntries(raw)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		for _, e := range entries {
			if e.Secret == "" {
				continue
			}
			bindings = append(bindings, pluginrt.SecretBinding{
				Setting: e.Secret, Scheme: ad.Scheme, Hostname: ad.Hostname, Port: ad.Port, Header: e.Header,
			})
		}
	}

	// OAuth broker: replace the stored refresh token under its setting's name
	// with the access token refreshed in phase one, so the plugin's ordinary
	// secret binding injects a Bearer header. The refresh token itself never
	// leaves the secrets store, and the access token never appears in the
	// JavaScript settings: the substitution happens after they were built. The
	// per-call redactor below is extended with the access token, so an echo of
	// it in plugin output is scrubbed even though it is not a stored secret.
	if plugin.Meta.OAuth != nil {
		secretMap[plugin.Meta.OAuth.RefreshTokenSetting] = access
	}

	sockets := make([]pluginrt.ApprovedSocket, 0, len(plugin.Meta.Permissions.Sockets))
	for _, sk := range plugin.Meta.Permissions.Sockets {
		as, err := resolveSocket(sk, inst.Settings, inst.ApprovedPrivateNet)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		sockets = append(sockets, as)
	}

	// The live snapshot is current while the store lock is held: every secret
	// change installs its new snapshot in the same locked section, and phase
	// one already rebuilt it outside the lock. Read the newest installed one.
	snap := s.redactor.Snapshot()
	if snap == nil {
		return pluginrt.Call{}, nil, errors.New("plugins: secret redaction snapshot is unavailable")
	}
	// The OAuth access token is not a stored secret, so the snapshot cannot
	// know it; extend the per-call redactor with it so any echo of the token
	// in plugin output is still scrubbed.
	if plugin.Meta.OAuth != nil && access != "" {
		extended, err := snap.With(access)
		if err != nil {
			return pluginrt.Call{}, nil, fmt.Errorf("redact the OAuth access token: %w", err)
		}
		snap = extended
	}

	var recordStore pluginrt.RecordStore
	if s.records != nil && len(plugin.Meta.Records) > 0 {
		var legacy bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM plugin_records WHERE instance_id = ? AND workspace_id IS NOT NULL AND workspace_id != ''
		)`, inst.ID).Scan(&legacy); err != nil {
			return pluginrt.Call{}, nil, fmt.Errorf("check plugin records: %w", err)
		}
		if legacy {
			return pluginrt.Call{}, nil, errors.New("plugin records need migration from workspace-scoped storage")
		}
		// Plugin records are shared across workspaces.
		b, err := s.records.Bind(inst.ID, "", plugin.Meta.Records)
		if err != nil {
			return pluginrt.Call{}, nil, err
		}
		recordStore = b
	}
	call := pluginrt.Call{
		Records:    recordStore,
		PluginID:   plugin.ID,
		InstanceID: inst.ID,
		Code:       plugin.Source,
		Permissions: pluginrt.Permissions{
			Helpers:        append([]string(nil), plugin.Meta.Permissions.Helpers...),
			Destinations:   dests,
			SecretBindings: bindings,
			RawSecrets:     append([]string(nil), plugin.Meta.Permissions.RawSecrets...),
			Sockets:        sockets,
			SocketSecrets:  append([]string(nil), plugin.Meta.Permissions.SocketSecrets...),
		},
		Secrets:  secretMap,
		Redactor: snap,
		Registry: s.registry,
	}
	return call, jsSettings, nil
}

// resolveSocket turns a socket declaration and the instance's settings into an
// approved endpoint. The host and port are the user's settings; the security
// mode must be one the core allows, so a bad value fails here and never dials.
func resolveSocket(sk pluginmeta.Socket, settings map[string]any, allowPrivate bool) (pluginrt.ApprovedSocket, error) {
	host, _ := settings[sk.HostSetting].(string)
	security, _ := settings[sk.SecuritySetting].(string)
	var port int
	switch v := settings[sk.PortSetting].(type) {
	case int:
		port = v
	case int64:
		port = int(v)
	case float64:
		port = int(v)
	}
	if host == "" || port < 1 || port > 65535 || (security != "tls" && security != "starttls") {
		return pluginrt.ApprovedSocket{}, fmt.Errorf("%w: socket %q needs a host, a port and tls or starttls", ErrInvalid, sk.Name)
	}
	return pluginrt.ApprovedSocket{Name: sk.Name, Hostname: strings.ToLower(strings.TrimSpace(host)),
		Port: uint16(port), Security: security, AllowPrivate: allowPrivate}, nil
}

// resolveDestination converts a manifest destination declaration into an approved target.
func resolveDestination(d pluginmeta.Destination, settings map[string]any, allowHTTP, allowPrivate bool) (pluginrt.ApprovedDestination, error) {
	var raw string
	if d.URL != nil {
		raw = *d.URL
	} else if d.FromSetting != nil {
		val, ok := settings[*d.FromSetting].(string)
		if !ok {
			return pluginrt.ApprovedDestination{}, fmt.Errorf("%w: missing url setting %q", ErrInvalid, *d.FromSetting)
		}
		raw = val
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return pluginrt.ApprovedDestination{}, fmt.Errorf("%w: invalid destination URL", ErrInvalid)
	}
	scheme := strings.ToLower(u.Scheme)
	var port uint64
	switch scheme {
	case "https":
		port = 443
	case "http":
		if !allowHTTP {
			return pluginrt.ApprovedDestination{}, ErrUnapproved
		}
		port = 80
	default:
		return pluginrt.ApprovedDestination{}, ErrInvalid
	}
	if u.Port() != "" {
		port, err = strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return pluginrt.ApprovedDestination{}, ErrInvalid
		}
	}
	return pluginrt.ApprovedDestination{
		Scheme:            scheme,
		Hostname:          strings.ToLower(u.Hostname()),
		Port:              uint16(port),
		AllowPrivate:      allowPrivate,
		AllowInsecureHTTP: allowHTTP,
	}, nil
}

// validateCandidateSecrets ensures updated secrets fit within fail-closed redactor limits.
func (s *Store) validateCandidateSecrets(ctx context.Context, instanceID string, updates map[string]string, cleared map[string]bool) error {
	if len(updates) == 0 {
		return nil
	}
	if s.secrets == nil {
		return fmt.Errorf("%w: secrets store is required for secret settings", ErrInvalid)
	}
	// Collect existing secrets across all scopes, overriding this instance's updated/cleared keys,
	// and verify redact.New succeeds so an unredactable secret can never be persisted.
	var candidate []string
	refs, err := s.secrets.ListRefs(ctx, "")
	if err != nil {
		return err
	}
	scope := secretScope(instanceID)
	seenUpdated := make(map[string]bool)
	for _, ref := range refs {
		if ref.Scope == scope {
			if cleared[ref.Name] {
				continue
			}
			if val, ok := updates[ref.Name]; ok {
				candidate = append(candidate, val)
				seenUpdated[ref.Name] = true
				continue
			}
		}
		raw, err := s.secrets.Get(ctx, ref.Scope, ref.Name)
		if err != nil {
			return err
		}
		candidate = append(candidate, string(raw))
	}
	for name, val := range updates {
		if !seenUpdated[name] {
			candidate = append(candidate, val)
		}
	}
	if _, err := redact.New(candidate); err != nil {
		return fmt.Errorf("%w: %v", ErrRedactionLimit, err)
	}
	return nil
}

// secretScope returns the secrets.Store scope namespace for an instance.
func secretScope(instanceID string) string {
	return "plugin:" + instanceID
}

// secretSettingNames returns the set of setting names declared with type "secret".
func secretSettingNames(meta pluginmeta.Metadata) map[string]bool {
	out := make(map[string]bool)
	for _, s := range meta.Settings {
		if s.Type == "secret" {
			out[s.Name] = true
		}
	}
	return out
}

// declaredSettingNames returns the set of every setting name the plugin schema declares.
func declaredSettingNames(meta pluginmeta.Metadata) map[string]bool {
	out := make(map[string]bool, len(meta.Settings))
	for _, s := range meta.Settings {
		out[s.Name] = true
	}
	return out
}

// splitSettings separates non-secret settings from secret values before storage.
func splitSettings(meta pluginmeta.Metadata, values map[string]any) (map[string]any, map[string]string) {
	secretNames := secretSettingNames(meta)
	nonSecret := make(map[string]any)
	secretUpdates := make(map[string]string)
	for k, v := range values {
		if secretNames[k] {
			if s, ok := v.(string); ok {
				secretUpdates[k] = s
			}
		} else {
			nonSecret[k] = v
		}
	}
	return nonSecret, secretUpdates
}
