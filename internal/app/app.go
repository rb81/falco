// This file wires Falco together: storage, secrets, plugins, model resolver,
// worker runner, orchestrator, scheduler and the web server. cmd/falco only
// parses flags and signals; everything else lives here so tests can run the
// same assembly against a temporary directory.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"falco/internal/appconfig"
	"falco/internal/auth"
	"falco/internal/bundled"
	"falco/internal/calendar"
	"falco/internal/ctxprune"
	"falco/internal/inference"
	"falco/internal/instructions"
	"falco/internal/mcpclient"
	"falco/internal/nowctx"
	"falco/internal/orchestrator"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/scheduler"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
	"falco/internal/usage"
	"falco/internal/web"
	"falco/internal/workers"
	"falco/internal/workertools"
)

// Options configure one Falco process.
type Options struct {
	// DataDir holds the database and keys. It is created with owner-only access.
	DataDir string
	// Origin is the public address of the web UI, for example http://127.0.0.1:8484.
	Origin string
	// HTTPClient overrides the MCP egress transport (tests only).
	HTTPClient pluginrt.HTTPTransport
	// ProviderOptions are extra inference client options (tests only).
	ProviderOptions []inference.Option
}

// App owns every long-lived component.
type App struct {
	Server    *web.Server
	DB        *sql.DB
	Workers   *workers.Store
	Results   *results.Store
	Loop      *LiveLoop
	Waker     *scheduler.Waker
	Scheduler *scheduler.Scheduler
	Plugins   *plugins.Store
	Config    *appconfig.Store
	Hub       *web.Hub

	gateway    *orchestrator.Gateway
	chat       *chatModel
	runner     *runner.Runner
	tools      *toolRuntime
	skills     *skills.Store
	summarizer *modelSummarizer
	titles     *titler
	summaries  *ctxprune.SQLStore
	// loopSummaries serves the orchestrator, which prunes inside a transaction.
	loopSummaries memorySummaries
	reloadMu      sync.Mutex
	applied       loopSettings

	engine  *pluginrt.WazeroEngine
	closers []func() error
	once    sync.Once
}

// New opens all stores, installs the bundled plugins and builds the server.
// Nothing runs until Run is called.
func New(ctx context.Context, o Options) (*App, error) {
	if o.DataDir == "" {
		return nil, errors.New("app: data directory required")
	}
	a := &App{}
	ok := false
	defer func() {
		if !ok {
			_ = a.Close()
		}
	}()
	keys := filepath.Join(o.DataDir, "keys")
	for _, d := range []string{o.DataDir, keys} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("create data directory: %w", err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return nil, fmt.Errorf("protect data directory: %w", err)
		}
	}
	dbPath := filepath.Join(o.DataDir, "falco.db")
	db, err := storage.Open(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	a.DB = db
	a.closers = append(a.closers, db.Close)

	keyPath := filepath.Join(keys, "master.key")
	var sec *secrets.Store
	if _, statErr := os.Stat(keyPath); statErr == nil {
		sec, err = secrets.Open(ctx, db, keyPath)
	} else if errors.Is(statErr, os.ErrNotExist) {
		sec, err = secrets.Initialize(ctx, db, keyPath)
	} else {
		err = statErr
	}
	if err != nil {
		return nil, fmt.Errorf("open secrets: %w", err)
	}

	skillStore := skills.New(db)
	pluginStore := plugins.NewStore(db, sec, skillStore)
	if _, err := pluginStore.InstallBuiltIn(ctx, bundled.OpenAICompatible); err != nil {
		return nil, fmt.Errorf("install provider plugin: %w", err)
	}
	if err := pluginStore.UpgradeInstances(ctx, "openai-compatible", "1.1.0"); err != nil {
		return nil, fmt.Errorf("upgrade provider instances: %w", err)
	}
	if _, err := pluginStore.InstallBuiltIn(ctx, bundled.CalDAV); err != nil {
		return nil, fmt.Errorf("install calendar plugin: %w", err)
	}
	if err := pluginStore.UpgradeInstances(ctx, calendar.PluginID, calendar.PluginVersion); err != nil {
		return nil, fmt.Errorf("upgrade calendar instances: %w", err)
	}
	if err := mcpclient.SeedExa(ctx, pluginStore); err != nil {
		return nil, fmt.Errorf("seed Exa: %w", err)
	}
	if _, err := pluginStore.RefreshRedactor(ctx); err != nil {
		return nil, fmt.Errorf("load redactor: %w", err)
	}
	a.Plugins = pluginStore

	engine, err := pluginrt.NewWazeroEngine(ctx, pluginrt.WazeroConfig{})
	if err != nil {
		return nil, fmt.Errorf("start plugin runtime: %w", err)
	}
	a.engine = engine
	a.closers = append(a.closers, func() error { return engine.Close(context.Background()) })

	cfg := appconfig.NewStore(db)
	a.Config = cfg
	settings, err := cfg.GetRuntimeSettings(ctx)
	if err != nil {
		settings = appconfig.DefaultRuntimeSettings()
	}
	ws, err := workers.Open(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("open workers: %w", err)
	}
	a.Workers = ws
	a.closers = append(a.closers, ws.Close)
	rs, err := results.Open(ctx, dbPath, results.Limits{ChunkBytes: settings.ChunkTokens * 4, MaxBytes: results.DefaultMaxBytes})
	if err != nil {
		return nil, fmt.Errorf("open results: %w", err)
	}
	a.Results = rs
	a.closers = append(a.closers, rs.Close)

	policy := toolpolicy.NewStore(db)
	mcp := mcpclient.New(engine, pluginStore, policy, mcpclient.Options{HTTPClient: o.HTTPClient})
	cal := calendar.New(engine, pluginStore, policy, calendar.Options{HTTPClient: o.HTTPClient})
	// Calendar tools follow each instance's stored access level; do this
	// before tools are bound so the first run already sees them.
	if err := cal.SyncAll(ctx); err != nil {
		return nil, fmt.Errorf("sync calendar tools: %w", err)
	}
	resolver, err := inference.NewResolver(cfg, pluginStore, engine, o.ProviderOptions...)
	if err != nil {
		return nil, err
	}
	instr := instructions.New(db)
	// Every model call gets a fresh date, time and place note.
	resolver.Context = func(c context.Context) string {
		settings, _ := instr.GetContext(c)
		return nowctx.Render(time.Now(), settings)
	}
	usageStore, err := usage.New(ctx, db)
	if err != nil {
		return nil, err
	}
	resolver.OnUsage = func(c context.Context, u inference.UsageRecord) {
		conv, _ := c.Value(convKey{}).(string)
		worker, _ := c.Value(workerKey{}).(string)
		_ = usageStore.Record(context.WithoutCancel(c), conv, worker, u.Model, u.Usage.InputTokens, u.Usage.OutputTokens)
	}
	catalog, err := inference.NewCatalog(cfg)
	if err != nil {
		return nil, err
	}
	redactor := pluginStore.Redactor().Snapshot
	tools := workertools.New(policy)
	if err := skillStore.SeedBundle(ctx, []skills.CoreSkill{{ID: orchestratorSkillID, Version: "1", Text: orchestratorSkill}}); err != nil {
		return nil, fmt.Errorf("seed orchestrator skill: %w", err)
	}
	rt, err := newToolRuntime(ctx, ws, &routedExecutor{plugins: pluginStore, mcp: mcp, calendar: cal}, policy, skillStore, tools,
		func(c context.Context, instanceID string) (string, error) {
			inst, err := pluginStore.GetInstance(c, instanceID)
			return inst.PluginID, err
		})
	if err != nil {
		return nil, err
	}
	if err := rt.syncSkills(ctx); err != nil {
		return nil, fmt.Errorf("prepare tool skills: %w", err)
	}
	a.tools, a.skills = rt, skillStore
	run, err := runner.NewWithSkills(ctx, ws, rs, &workerModel{inner: resolver.WorkerModel(), tools: tools, workers: ws},
		rt.disp, skillStore, rt.associations(), 64, settings.LoopThreshold, runner.WithRedactorSource(redactor))
	if err != nil {
		return nil, fmt.Errorf("build runner: %w", err)
	}
	a.runner = run
	rt.runner = run
	summaries, err := ctxprune.NewSQLStore(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("open summaries: %w", err)
	}
	a.summaries = summaries
	a.summarizer = &modelSummarizer{config: cfg, resolver: resolver, redactor: redactor}

	a.Hub = web.NewHub()
	a.titles = &titler{db: db, config: cfg, resolver: resolver, redactor: redactor}
	var sched *scheduler.Scheduler
	gateway, err := orchestrator.New(ctx, ws, rs, run, orchestrator.Limits{
		MaxToolCalls: settings.MaxWorkerToolCalls, MaxSeconds: settings.MaxWorkerSeconds,
		DefaultToolCalls: settings.DefaultWorkerToolCalls, DefaultSeconds: settings.DefaultWorkerSeconds,
	},
		orchestrator.WithLimitsSource(orchestrator.SettingsLimits(cfg)),
		orchestrator.WithSpawnNotify(func() {
			if sched != nil {
				sched.Notify()
			}
		}),
		orchestrator.WithWorkerModels(cfg),
		orchestrator.WithLogRedactor(redactor))
	if err != nil {
		return nil, fmt.Errorf("build gateway: %w", err)
	}

	a.gateway = gateway
	a.chat = &chatModel{inner: resolver.ConversationModel(), hub: a.Hub, tools: tools, redactor: redactor}
	a.Loop = &LiveLoop{}
	if err := a.applyLimits(ctx); err != nil {
		return nil, fmt.Errorf("build orchestrator: %w", err)
	}
	loop := a.Loop

	hub := a.Hub
	report := func(id string, err error) {
		if err == nil || errors.Is(err, orchestrator.ErrBusy) || errors.Is(err, context.Canceled) {
			return
		}
		hub.SetError(id, errorText(err, redactor))
	}
	a.Waker, err = scheduler.NewWaker(scheduler.WakerConfig{
		Conversations: loop, Origin: ws.Origin, OnError: report,
	})
	if err != nil {
		return nil, err
	}
	waker := a.Waker
	sched, err = scheduler.New(scheduler.Config{
		Runner: run, Recover: ws.Recover,
		MaxWorkers: func(ctx context.Context) (int, error) {
			s, err := cfg.GetRuntimeSettings(ctx)
			if err != nil {
				return 0, err
			}
			return s.MaxConcurrentWorkers, nil
		},
		OnRun:   func(id string, _ error) { waker.WakeWorker(context.Background(), id) },
		OnError: func(err error) { hub.SetError("", errorText(err, redactor)) },
	})
	if err != nil {
		return nil, err
	}
	a.Scheduler = sched

	srv, err := web.New(web.Config{Origin: o.Origin}, web.Deps{
		DB: db, Auth: auth.New(db), Config: cfg, Plugins: pluginStore, Resolver: resolver, Catalog: catalog,
		Instructions: instructions.New(db), Skills: skillStore, Policy: policy, MCP: mcp, Calendar: cal, Gateway: gateway,
		Usage: usageStore, Loop: loop, Reload: a.Reload, Results: rs, Workers: ws, Waker: waker, Hub: a.Hub, AutoTitle: a.titles.Request,
		Redactor: func() *redact.Redactor { return redactor() },
	})
	if err != nil {
		return nil, err
	}
	a.Server = srv
	ok = true
	return a, nil
}

// Run starts the scheduler and waker, recovers interrupted conversations and
// serves the web UI on ln until ctx ends. It then waits for background work.
func (a *App) Run(ctx context.Context, ln net.Listener, certFile, keyFile string) error {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = a.Scheduler.Run(ctx) }()
	go func() { defer wg.Done(); a.Waker.Run(ctx) }()
	a.recoverConversations(ctx)
	err := a.Server.Serve(ctx, ln, certFile, keyFile)
	wg.Wait()
	return err
}

// recoverConversations marks conversations that were mid-run at the last
// shutdown, so they are reviewed rather than silently replayed.
func (a *App) recoverConversations(ctx context.Context) {
	rows, err := a.DB.QueryContext(ctx, `SELECT conversation_id FROM conversation_runs WHERE state = 'running'`)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()
	for _, id := range ids {
		if err := a.Loop.Recover(ctx, id); err != nil {
			a.Hub.SetError(id, "could not recover this conversation after a restart")
		}
	}
}

// Close releases every resource once, in reverse order of opening.
func (a *App) Close() error {
	var err error
	a.once.Do(func() {
		for i := len(a.closers) - 1; i >= 0; i-- {
			err = errors.Join(err, a.closers[i]())
		}
	})
	return err
}
