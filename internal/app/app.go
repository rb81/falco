// Package app wires Falco together: storage, secrets, plugins, model resolver,
// worker runner, orchestrator, scheduler and the web server. cmd/falco only
// parses flags and signals; everything else lives here so tests can run the
// same assembly against a temporary directory.
package app

import (
	"context"
	"database/sql"
	"errors"
	"falco/internal/library"
	"falco/internal/mailindex"
	"falco/internal/records"
	"falco/internal/recordsearch"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"falco/internal/appconfig"
	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/auth"
	"falco/internal/autopilot"
	"falco/internal/backup"
	"falco/internal/bundled"
	"falco/internal/calendar"
	"falco/internal/cards"
	"falco/internal/channel"
	"falco/internal/content"
	"falco/internal/ctxprune"
	"falco/internal/deletion"
	"falco/internal/embed"
	"falco/internal/fileaccess"
	"falco/internal/files"
	"falco/internal/guardian"
	"falco/internal/help"
	"falco/internal/inbox"
	"falco/internal/inference"
	"falco/internal/instructions"
	"falco/internal/mcpclient"
	"falco/internal/memory"
	"falco/internal/nowctx"
	"falco/internal/orchestrator"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/pluginstore"
	"falco/internal/reading"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/scheduler"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/timers"
	"falco/internal/todos"
	"falco/internal/toolpolicy"
	"falco/internal/usage"
	"falco/internal/voice"
	"falco/internal/web"
	"falco/internal/workers"
	"falco/internal/workertools"
	"falco/internal/workspaces"
)

// Options configure one Falco process.
type Options struct {
	// DataDir holds the database and keys. It is created with owner-only access.
	DataDir string
	// Origin is the public address of the web UI, for example http://127.0.0.1:8484.
	Origin string
	// BehindProxy serves plain HTTP from a trusted reverse proxy. A zero
	// ProxyIP accepts only loopback TCP peers.
	BehindProxy bool
	ProxyIP     netip.Addr
	// EmbedServer is the path of the llama-server binary used for local
	// embeddings, and EmbedServerSHA256 its pinned hash (optional). Without a
	// binary, embeddings stay idle and search uses keywords only.
	EmbedServer       string
	EmbedServerSHA256 string
	// Version is the release version of the running binary, stamped at build
	// time by cmd/falco ("dev" for development builds). The web layer reports
	// it through GET /api/version.
	Version string
	// HTTPClient overrides the MCP egress transport (tests only).
	HTTPClient pluginrt.HTTPTransport
	// ProviderOptions are extra inference client options (tests only).
	ProviderOptions []inference.Option
	// Restart asks the process to shut down gracefully and start itself
	// again. main wires it to a self re-exec; tests leave it nil.
	Restart func()
}

// App owns every long-lived component.
type App struct {
	attachments *attachments.Store
	cards       *cards.Service
	memory      *memory.Service
	Server      *web.Server
	DB          *sql.DB
	// Backups creates and lists the encrypted archives of this data directory.
	Backups   *backup.Service
	Workers   *workers.Store
	Results   *results.Store
	Embed     *embed.Service
	Loop      *LiveLoop
	Waker     *scheduler.Waker
	Scheduler *scheduler.Scheduler
	Plugins   *plugins.Store
	Config    *appconfig.Store
	// FileTargets is the backend-neutral host interface for reviewing remote file targets.
	FileTargets web.FileEndpointApprovals
	// FileConnector tests typed file-account settings and connects saved accounts.
	FileConnector web.FileConnector
	// FileAccountStatus reports current authorized tools and non-mutating connection checks.
	FileAccountStatus web.FileAccountStatus
	// OwnerFiles serves authenticated owner browsing, transfers and retained-root actions.
	OwnerFiles web.OwnerFiles
	// OwnerFileMutations serves version-checked owner file moves and deletions.
	OwnerFileMutations web.OwnerFileMutations
	Hub                *web.Hub

	timers *timers.Service
	// todos is the personal To-do store the chat agent plans with.
	todos *todos.Service
	// recordSearch lets the agent search plugin record text.
	recordSearch *recordsearch.Service
	// Library holds the user's documents and indexes them in the background.
	Library *library.Store
	// Records is the plugin record store, shared with the settings page.
	Records    *records.Store
	deletions  *deletion.Service
	channel    *channel.Client
	receiver   *channel.Receiver
	calendar   *calendar.Client
	reading    *reading.Client
	db         *sql.DB
	guardSrc   *guardianSource
	gateway    *orchestrator.Gateway
	chat       *chatModel
	runner     *runner.Runner
	tools      *toolRuntime
	skills     *skills.Store
	summarizer *modelSummarizer
	autopilot  *autopilot.Store
	titles     *titler
	summaries  *ctxprune.SQLStore
	// loopSummaries serves the orchestrator, which prunes inside a transaction.
	loopSummaries memorySummaries
	reloadMu      sync.Mutex
	applied       loopSettings
	warnedWindows seenSet

	voice     *voice.Service
	engine    *pluginrt.WazeroEngine
	files     *files.Client
	fileOwner *fileOwnerManager
	// workspaces stores the named groups of conversations, including the
	// system-owned Back Office workspace the trigger pathway writes to.
	workspaces *workspaces.Store
	closers    []func() error
	once       sync.Once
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
	// Retired plugin ids are refused at install: an upload or registry
	// download reusing one would install fine and then be silently
	// uninstalled, with all its data, at the next start.
	pluginStore.Refuse(retiredPlugins...)
	recordStore := records.New(db)
	pluginStore.SetRecords(recordStore)
	a.Records = recordStore
	bundledPlugins, err := bundled.NewCatalog(pluginStore)
	if err != nil {
		return nil, err
	}
	// Consolidate the local voice plugins before the retired ones are removed:
	// the migration detects them, installs their replacements and moves their
	// downloaded models. A migration failure must not brick startup: the old
	// plugins keep working, their removal is skipped so nothing is deleted
	// half-migrated, and the next start retries.
	migrated := true
	if err := migrateVoicePlugins(ctx, pluginStore, bundledPlugins, voice.NewPrefsStore(db), filepath.Join(o.DataDir, "voice")); err != nil {
		migrated = false
		log.Printf("voice plugin migration failed, keeping the retired plugins and retrying next start: %v", err)
	}
	if migrated {
		if err := removeRetiredPlugins(ctx, pluginStore); err != nil {
			return nil, err
		}
	}
	if err := bundledPlugins.Sync(ctx); err != nil {
		return nil, fmt.Errorf("install bundled plugins: %w", err)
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
	// Calls that make images or audio need a larger memory ceiling than any
	// other call, so they run on a second engine that starts on first use.
	mediaEngine := pluginrt.NewLazyEngine(func(context.Context) (pluginrt.Engine, error) {
		return pluginrt.NewWazeroEngine(context.Background(), pluginrt.WazeroConfig{MemoryPages: inference.MediaMemoryPages})
	})
	a.closers = append(a.closers, func() error { return mediaEngine.Close(context.Background()) })
	providerOptions := append([]inference.Option{inference.WithMediaEngine(mediaEngine)}, o.ProviderOptions...)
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
	model, _ := embed.Lookup(embed.DefaultModelID())
	engineRoot := filepath.Join(o.DataDir, "runtime")
	engineBinary := o.EmbedServer
	if engineBinary == "" {
		engineBinary = embed.InstalledBinary(engineRoot)
	}
	embedEngine := embed.NewServer(embed.ServerConfig{Binary: engineBinary, BinarySHA256: o.EmbedServerSHA256,
		ModelPath: filepath.Join(o.DataDir, "models", "embeddings", model.File), ModelSHA256: model.SHA256,
		Threads: 2, Idle: 5 * time.Minute})
	a.Embed = embed.New(db, filepath.Join(o.DataDir, "models", "embeddings"), embedEngine)
	a.Embed.ConfigureRuntime(engineRoot, o.EmbedServer)
	// The old remote-provider key is no longer used; remove it if it is still there.
	_ = sec.Delete(ctx, "embeddings", "remote-api-key")
	a.recordSearch = recordsearch.New(pluginStore, a.Embed)
	a.Library = library.New(db)
	a.Library.SetSearcher(a.Embed)

	policy := toolpolicy.NewStore(db)
	fileBackends := files.NewBackendRegistry()
	if err := registerRemoteFileBackends(fileBackends); err != nil {
		return nil, fmt.Errorf("register remote file backends: %w", err)
	}
	fileReferences := files.NewReferenceStore(db)
	a.files = files.NewRuntime(engine, pluginStore, policy, fileReferences, fileBackends, files.DefaultCallTimeout)
	targetApprovals := files.NewTargetApprovals(db, pluginStore, fileBackends)
	a.files.SetTargetApprovals(targetApprovals)
	a.FileAccountStatus = &fileAccountStatus{client: a.files}
	a.FileConnector = &fileConnector{client: a.files, targets: targetApprovals, reload: a.Reload}
	a.FileTargets = &fileTargetManager{targets: targetApprovals, reload: a.Reload}
	a.fileOwner = newFileOwnerManager(db, pluginStore, fileReferences, targetApprovals, a.files, fileBackends)
	a.OwnerFiles = a.fileOwner
	a.OwnerFileMutations = a.fileOwner
	cardSvc := cards.NewService(db, pluginStore, ws.Origin, func(text string) (string, error) {
		r := pluginStore.Redactor().Snapshot()
		if r == nil {
			return "", errors.New("secret redaction is not available")
		}
		return r.Redact(text)
	})
	a.cards = cardSvc
	a.memory = memory.New(db, a.Embed)
	a.todos = todos.New(db, todos.Options{Content: content.New(db), Cards: cardSvc,
		Zone: func(ctx context.Context) string {
			st, err := instructions.New(db).GetContext(ctx)
			if err != nil || st.Timezone == "" {
				return "UTC"
			}
			return st.Timezone
		},
		// A task-native reminder lands in the notification bell, so the nudge
		// follows the owner instead of only the conversation that set a timer.
		// The notifications table is created with the web server, which this
		// constructor runs before, so the insert is safe from the first sweep.
		Remind: func(ctx context.Context, tk todos.Task) error {
			_, err := db.ExecContext(ctx, `INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
				VALUES ('todo_reminder', 'Task due soon', substr(?, 1, 200), '#/todos/' || ?, '', ?)`,
				tk.Title+" — due "+tk.DueAt.UTC().Format("2006-01-02 15:04")+" UTC", tk.GroupID,
				time.Now().UTC().Format(time.RFC3339))
			return err
		}})
	a.todos.SetSearcher(a.Embed)
	mcp := mcpclient.New(engine, pluginStore, policy, mcpclient.Options{HTTPClient: o.HTTPClient, Cards: cardSvc})
	chanRecords := channel.NewStore(db)
	invMail := &calendarMailer{}
	cal := calendar.New(engine, pluginStore, policy, calendar.Options{
		HTTPClient: o.HTTPClient, Cards: cardSvc, DB: db, Contacts: chanRecords.Contacts, Mailer: invMail,
	})
	guardSrc := &guardianSource{config: cfg}
	a.guardSrc = guardSrc
	a.db = db
	a.workspaces = workspaces.New(db)
	chn := channel.New(engine, pluginStore, policy, chanRecords, channel.Options{
		Judge:    guardian.New(guardSrc),
		NotifyTx: a.triggerTx,
		Wake: func(id string) {
			if a.Waker != nil {
				a.Waker.Wake(id)
			}
		},
		Search: a.Embed,
		Cards:  cardSvc,
	})
	a.receiver = channel.NewReceiver(chn, channel.ReceiverOptions{})
	invMail.channel = chn
	// A contact the user approves may release calendar actions held for it.
	chanRecords.Contacts.OnApproved(func(typ, identifier string) {
		if typ == "email" {
			cal.Release(context.Background(), identifier)
		}
	})
	a.calendar = cal
	// Web reading: the adapter fetches approved addresses and hands them to a
	// reading plugin; the chat agent gets web_fetch and web_read from it.
	a.reading = reading.New(engine, pluginStore, reading.Options{DB: db})
	// Calendar tools follow each instance's stored access level; do this
	// before tools are bound so the first run already sees them.
	if err := cal.SyncAll(ctx); err != nil {
		return nil, fmt.Errorf("sync calendar tools: %w", err)
	}
	if err := chn.SyncAll(ctx); err != nil {
		return nil, fmt.Errorf("sync channel tools: %w", err)
	}
	if err := a.files.SyncAll(ctx); err != nil {
		return nil, fmt.Errorf("sync files tools: %w", err)
	}
	// A send that was in flight at the last stop may or may not have gone
	// out; it is marked uncertain and never retried automatically.
	if _, err := chanRecords.RecoverSending(ctx); err != nil {
		return nil, fmt.Errorf("recover channel messages: %w", err)
	}
	// Every timer fire opens a fresh Back Office chat through the trigger
	// pathway and wakes the agent there. The waker is created later in this
	// function, so the closure reads it when a timer fires.
	timerSvc := timers.New(db, chn, timers.Options{
		Trigger: func(c context.Context, tx *sql.Tx, title, text string) (string, error) {
			return a.triggerTx(c, tx, title, text, 0)
		},
		IsUncertain: func(err error) bool {
			return errors.Is(err, channel.ErrUncertain) || errors.Is(err, channel.ErrTimeout)
		},
		Wake: func(conversationID string) {
			if a.Waker != nil {
				a.Waker.Wake(conversationID)
			}
		},
	})
	if err := timerSvc.Recover(ctx); err != nil {
		return nil, fmt.Errorf("recover timers: %w", err)
	}
	a.timers = timerSvc
	a.channel = chn
	resolver, err := inference.NewResolver(cfg, pluginStore, engine, providerOptions...)
	if err != nil {
		return nil, err
	}
	guardSrc.resolver = resolver
	a.Embed.SetProvider(&embedProvider{store: pluginStore, resolver: resolver})
	instr := instructions.New(db)
	// Every model call gets a fresh date, time and place note.
	resolver.Context = func(c context.Context) string {
		settings, _ := instr.GetContext(c)
		text := nowctx.Render(time.Now(), settings)
		// Tell the model who the user is (the name only, never addresses) and
		// who the assistant is, so a worker never mixes the two up.
		if profile, err := instr.GetProfile(c); err == nil && profile.Name != "" {
			text += "\nThe assistant is named " + strconv.Quote(profile.Name) + ". The user is a different person."
		}
		if me, err := chanRecords.Contacts.Me(c); err == nil {
			text += "\nThe user's name is " + strconv.Quote(me.Name) + "."
		} else {
			text += "\nThe user's name is not known. Do not guess it or use the assistant's name for the user."
		}
		return text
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
	catalog := inference.NewCatalog(cfg, pluginStore, engine, providerOptions...)
	redactor := pluginStore.Redactor().Snapshot
	tools := workertools.New(policy)
	// The delegation advice now lives in the fixed prompt. Drop the skill an
	// earlier version seeded; removing an unknown skill is harmless.
	if err := skillStore.Remove(ctx, "worker-delegation"); err != nil {
		return nil, fmt.Errorf("remove retired delegation skill: %w", err)
	}
	// Seed the bundled core skills (see core_skills.go) and the help center
	// files, so the chat agent can load them by id with load_skill and read
	// them on demand with read_help.
	if err := skillStore.SeedBundle(ctx, CoreSkills()); err != nil {
		return nil, fmt.Errorf("seed core skills: %w", err)
	}
	if err := help.Seed(ctx, skillStore, content.New(db)); err != nil {
		return nil, fmt.Errorf("seed help center: %w", err)
	}
	rt, err := newToolRuntime(ctx, ws, &routedExecutor{plugins: pluginStore, mcp: mcp, calendar: cal, channel: chn, files: a.files}, policy, skillStore, tools,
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
	attStore := attachments.NewStore(db, rs)
	a.attachments = attStore
	chn.SetFiles(fileaccess.New(a.Library, attStore, artifacts.NewStore(db)))
	run, err := runner.NewWithSkills(ctx, ws, rs, &workerModel{inner: resolver.WorkerModel(), tools: tools, workers: ws, files: attStore, library: a.Library},
		rt.disp, skillStore, rt.associations(), 64, settings.LoopThreshold, runner.WithRedactorSource(redactor))
	if err != nil {
		return nil, fmt.Errorf("build runner: %w", err)
	}
	run.SetLibrary(func(ctx context.Context, id string, start, count int) (runner.LibraryPage, error) {
		page, err := a.Library.Read(ctx, library.Visible{All: true}, id, start, count)
		if err != nil {
			return runner.LibraryPage{}, err
		}
		out := runner.LibraryPage{Name: page.Name, Total: page.TotalChunks, First: start}
		for _, c := range page.Chunks {
			out.Chunks = append(out.Chunks, c.Text)
		}
		return out, nil
	})
	fileTools := &workerFileTools{library: a.Library, workers: ws, skills: skillStore, content: content.New(db), meaning: a.Embed, created: map[string]map[string]bool{}}
	run.SetFileTools(fileTools)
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
		orchestrator.WithWorkerModels(resolver.WorkerCatalog()),
		orchestrator.WithWorkerFiles(attStore),
		orchestrator.WithWorkerLibrary(func(ctx context.Context, id string) error {
			f, err := a.Library.Get(ctx, id)
			if err == nil && f.Status != library.StatusReady {
				err = library.ErrNotReady
			}
			return err
		}),
		orchestrator.WithSearch(a.Embed),
		orchestrator.WithLogRedactor(redactor),
		orchestrator.WithWorkerUsage(func(c context.Context, id string) (calls, in, out int64, err error) {
			sum, err := usageStore.Worker(c, id)
			for _, m := range sum.Models {
				calls, in, out = calls+m.Calls, in+m.Input, out+m.Output
			}
			return calls, in, out, err
		}))
	if err != nil {
		return nil, fmt.Errorf("build gateway: %w", err)
	}

	a.gateway = gateway
	a.chat = &chatModel{
		inner: resolver.ConversationModel(), hub: a.Hub, tools: tools, redactor: redactor,
		showThoughts: func(ctx context.Context) bool {
			on, err := orchestrator.ShowThoughts(ctx, db)
			return err == nil && on
		},
	}
	files := voice.NewFiles(filepath.Join(o.DataDir, "voice"))
	downloads := voice.NewDownloader(files, voice.EgressFetcher{})
	a.closers = append(a.closers, func() error { downloads.Close(); return nil })
	a.voice = &voice.Service{Client: voice.NewClient(engine, pluginStore), Files: files, Downloads: downloads,
		Prefs: voice.NewPrefsStore(db), Modules: moduleSource{official: bundledPlugins, store: pluginStore}, Modes: voice.NewModes()}
	a.chat.voice = &voiceHooks{client: a.voice.Client, prefs: a.voice.Prefs}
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
	a.autopilot, err = autopilot.New(ctx, db)
	if err != nil {
		return nil, err
	}
	// The controller wraps the loop so a run that only used up its limits is
	// restarted for chats with autopilot on. It needs the waker, created next.
	pilot := &autopilot.Controller{
		Store: a.autopilot, Inner: loop,
		Tokens: usageStore.ConversationTokens,
		Wake: func(id string) {
			if a.Waker != nil {
				a.Waker.Wake(id)
			}
		},
	}
	a.Waker, err = scheduler.NewWaker(scheduler.WakerConfig{
		Conversations: pilot, Origin: ws.Origin, OnError: report,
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
		OnRun: func(id string, err error) {
			// A worker whose run ended no longer creates files: drop its
			// created-files entry when it is terminal, so that map stays
			// bounded by live workers.
			fileTools.forgetIfTerminal(context.Background(), id)
			waker.WakeWorker(context.Background(), id)
			// Log the failure cause so worker errors are diagnosable. The
			// error is already protected by the runner's redactor; errorText
			// applies the latest snapshot before it reaches the log or hub.
			if err != nil {
				text := errorText(err, redactor)
				log.Printf("worker %s: %s", id, text)
				hub.SetError("", "Worker "+id[:12]+": "+text)
			}
		},
		OnError: func(err error) { hub.SetError("", errorText(err, redactor)) },
	})
	if err != nil {
		return nil, err
	}
	a.Scheduler = sched

	a.deletions = deletion.New(db, a.Loop, a.Hub.ClearError)
	a.Backups = backup.New(db, o.DataDir)
	pluginStoreState := pluginstore.NewStore(db)
	pluginStoreClient, err := pluginstore.NewClient()
	if err != nil {
		return nil, err
	}
	pluginCheck := func(ctx context.Context, code string) error { return pluginrt.CheckSource(ctx, engine, code) }
	pluginModuleCheck := func(ctx context.Context, code, kind string) error {
		return pluginrt.CheckModule(ctx, engine, code, kind)
	}
	// Check the registry for newer versions of installed plugins. The check
	// runs only while the store is active; offline or listing failures are
	// logged and skipped so startup never depends on the network.
	if results, err := pluginStoreClient.CheckUpdates(ctx, pluginStoreState, pluginStore, pluginCheck, pluginModuleCheck); err != nil {
		log.Printf("plugin store update check: %v", err)
	} else {
		for _, r := range results {
			if r.Skipped != "" {
				log.Printf("plugin store update %s %s to %s skipped: %s", r.ID, r.From, r.To, r.Skipped)
			} else {
				log.Printf("plugin store update %s %s to %s installed", r.ID, r.From, r.To)
			}
		}
	}
	srv, err := web.New(web.Config{Origin: o.Origin, Version: o.Version, BehindProxy: o.BehindProxy, ProxyIP: o.ProxyIP}, web.Deps{
		DB: db, Auth: auth.New(db), Config: cfg, Plugins: pluginStore, Records: recordStore, Resolver: resolver, Catalog: catalog,
		Store: pluginStoreState, StoreClient: pluginStoreClient,
		Instructions: instructions.New(db), Skills: skillStore, Policy: policy, MCP: mcp, Calendar: cal, Channel: chn, Receiver: a.receiver, Timers: timerSvc, Bundled: bundledPlugins, Gateway: gateway, Reading: a.reading,
		Usage: usageStore, Autopilot: a.autopilot, Embed: a.Embed, Workspaces: a.workspaces, Library: a.Library, Loop: loop, Deletions: a.deletions, Reload: a.Reload, PluginCheck: pluginCheck, PluginModuleCheck: pluginModuleCheck, Results: rs, Artifacts: artifacts.NewStore(db), Attachments: attStore, Refs: newRefs(chanRecords, attStore, a.Library), Cards: cardSvc, Memory: a.memory, Todos: a.todos, Workers: ws, Waker: waker, Hub: a.Hub, Voice: a.voice, AutoTitle: a.titles.Request, Backups: a.Backups, Restart: o.Restart,
		Redactor: func() *redact.Redactor { return redactor() }, FileConnector: a.FileConnector, FileAccountStatus: a.FileAccountStatus,
		OwnerFiles: a.OwnerFiles, OwnerFileMutations: a.OwnerFileMutations,
	})
	if err != nil {
		return nil, err
	}
	a.Server = srv
	ok = true
	return a, nil
}

// loopDrainTimeout bounds how long Run waits for the background loops after
// the server stops. A loop blocked on I/O (a mail watch can sit in a socket
// read for minutes) must not hold the process — and a requested restart —
// hostage: the caller decides what a stuck drain means.
const loopDrainTimeout = 10 * time.Second

// ErrLoopsStuck marks a shutdown where the background loops did not finish
// within loopDrainTimeout. A restart re-execs anyway (the kernel reclaims
// everything); a plain stop exits.
var ErrLoopsStuck = errors.New("app: background loops did not stop within the drain timeout")

// Run starts the scheduler and waker, recovers interrupted conversations and
// serves the web UI on ln until ctx ends. It then waits for background work,
// bounded by loopDrainTimeout.
func (a *App) Run(ctx context.Context, ln net.Listener, certFile, keyFile string) error {
	var wg sync.WaitGroup
	wg.Add(13)
	go func() { defer wg.Done(); a.Embed.Run(ctx) }()
	go func() { defer wg.Done(); a.Library.Run(ctx) }()
	go func() { defer wg.Done(); a.todos.Run(ctx) }()
	go func() { defer wg.Done(); a.runBackOfficePrune(ctx) }()
	go func() {
		defer wg.Done()
		inbox.RunChatIndex(ctx, a.DB, func(error) {
			const message = "Chat search indexing failed; retrying."
			log.Print(message)
			a.Hub.SetError("", message)
		})
	}()
	// Index mail received before search existed; later mail is indexed as it arrives.
	go func() {
		defer wg.Done()
		mailindex.RunRetrying(ctx, a.DB, time.Second, 10*time.Second, func(error) {
			const message = "Mail search indexing failed; retrying."
			log.Print(message)
			a.Hub.SetError("", message)
		})
	}()
	go func() { defer wg.Done(); a.deletions.Run(ctx) }()
	go func() { defer wg.Done(); a.timers.Run(ctx) }()
	go func() { defer wg.Done(); a.receiver.Run(ctx) }()
	go func() { defer wg.Done(); a.calendar.RunRefresh(ctx) }()
	go func() { defer wg.Done(); _ = a.Scheduler.Run(ctx) }()
	go func() { defer wg.Done(); a.Waker.Run(ctx) }()
	go func() { defer wg.Done(); a.Backups.Run(ctx) }()
	a.recoverConversations(ctx)
	err := a.Server.Serve(ctx, ln, certFile, keyFile)
	if !waitDrained(&wg, loopDrainTimeout) {
		if err != nil {
			return errors.Join(err, ErrLoopsStuck)
		}
		return ErrLoopsStuck
	}
	return err
}

// waitDrained waits for wg, reporting false when the timeout hits first.
func waitDrained(wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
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
