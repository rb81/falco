// This file holds optional, trusted gateway and loop configuration.
package orchestrator

import (
	"context"
	"encoding/json"
	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/cards"
	"falco/internal/content"
	"falco/internal/ctxprune"
	"falco/internal/embed"
	"falco/internal/library"
	"falco/internal/mailindex"
	"falco/internal/memory"
	"falco/internal/reading"
	"falco/internal/recordsearch"
	"falco/internal/timers"
	"falco/internal/todos"

	"falco/internal/appconfig"
	"falco/internal/redact"
	"falco/internal/skills"
)

// WorkerModelCatalog lists and resolves named worker models.
// appconfig.Store implements it.
type WorkerModelCatalog interface {
	AvailableWorkerModels(ctx context.Context) ([]appconfig.WorkerModel, error)
	ResolveWorkerModel(ctx context.Context, name string) (appconfig.WorkerModel, error)
}

// SettingsReader reads the current runtime settings; appconfig.Store implements it.
type SettingsReader interface {
	GetRuntimeSettings(ctx context.Context) (appconfig.RuntimeSettings, error)
}

// GatewayOption is trusted application configuration, never model input.
type GatewayOption func(*Gateway)

// WithWorkerModels lets spawn select a worker model by name. The resolved name
// is stored in the worker definition.
func WithWorkerModels(catalog WorkerModelCatalog) GatewayOption {
	return func(g *Gateway) { g.models = catalog }
}

// WithWorkerFiles lets spawn hand a conversation's attached files to a worker.
func WithWorkerFiles(store *attachments.Store) GatewayOption {
	return func(g *Gateway) { g.files = store }
}

// WithWorkerLibrary lets spawn hand Library files to a worker by reference.
// check reports whether a file exists and is ready to read.
func WithWorkerLibrary(check func(ctx context.Context, fileID string) error) GatewayOption {
	return func(g *Gateway) { g.library = check }
}

// WithLimitsSource re-reads worker limits on every spawn so settings changes apply.
func WithLimitsSource(source func(context.Context) (Limits, error)) GatewayOption {
	return func(g *Gateway) { g.limitsSource = source }
}

// SettingsLimits builds a limits source from saved runtime settings.
func SettingsLimits(reader SettingsReader) func(context.Context) (Limits, error) {
	return func(ctx context.Context) (Limits, error) {
		settings, err := reader.GetRuntimeSettings(ctx)
		if err != nil {
			return Limits{}, err
		}
		return Limits{
			MaxToolCalls: settings.MaxWorkerToolCalls, MaxSeconds: settings.MaxWorkerSeconds,
			DefaultToolCalls: settings.DefaultWorkerToolCalls, DefaultSeconds: settings.DefaultWorkerSeconds,
		}, nil
	}
}

// WithSpawnNotify calls notify after each worker is queued, for example to wake a scheduler.
// The function must not block.
func WithSpawnNotify(notify func()) GatewayOption {
	return func(g *Gateway) { g.notify = notify }
}

// WithLogRedactor redacts call-log details with the current secrets when they are read.
func WithLogRedactor(source func() *redact.Redactor) GatewayOption {
	return func(g *Gateway) { g.redactor = source }
}

// WithWorkerUsage gives inspect each worker's model-call and token counts.
func WithWorkerUsage(source WorkerUsageSource) GatewayOption {
	return func(g *Gateway) { g.usage = source }
}

// LoopOption is trusted application configuration, never model input.
type LoopOption func(*Loop)

// WithSkills enables the load_skill tool. The map binds each loadable skill ID
// to the internal tool it explains. Only entries whose tool is a known
// internal orchestrator tool (a name in internalTools, never load_skill itself)
// are kept; every other entry is ignored, so skills for external or MCP tools
// can never be loaded here. A map cannot repeat an ID, so one ID always maps
// to exactly one tool. If store is nil or no valid entry remains, l.skills and
// l.skillTools stay nil and load_skill is neither listed nor callable. NewLoop
// still rejects a skills store that does not share the conversation database.
func WithSkills(store *skills.Store, internalToolBySkill map[string]string) LoopOption {
	return func(l *Loop) {
		if store == nil {
			return
		}
		valid := make(map[string]string, len(internalToolBySkill))
		for id, tool := range internalToolBySkill {
			// Only a skill that explains a known internal tool may ever be
			// loaded here; anything else is dropped, never dispatched.
			if id == "" || len(id) > skills.MaxIDBytes || tool == "load_skill" || findTool(tool) == nil {
				continue
			}
			valid[id] = tool
		}
		if len(valid) == 0 {
			return
		}
		l.skills = store
		l.skillTools = valid
	}
}

// The application configuration store provides both lookups.
var (
	_ WorkerModelCatalog = (*appconfig.Store)(nil)
	_ SettingsReader     = (*appconfig.Store)(nil)
)

// WithAttachments lets the agent see the pictures of the newest user message
// that has any. The store also checks files handed to workers.
func WithAttachments(store *attachments.Store) LoopOption {
	return func(l *Loop) { l.attachments = store }
}

// WithMemory enables the memory tool and the per-message memory suggestions
// for the chat agent. Workers never see memories.
func WithMemory(service *memory.Service) LoopOption {
	return func(l *Loop) { l.memory = service }
}

// WithTodos enables the ten To-dos tools (list_groups, add_group, edit_group,
// delete_group, list_tasks, add_task, edit_task, move_task, move_group,
// delete_task) and the todos search area for the chat agent. Workers never see
// To-dos.
func WithTodos(service *todos.Service) LoopOption {
	return func(l *Loop) { l.todos = service }
}

// WithCards enables the presentation_card tool, which lets the chat agent
// write card templates and show cards (see docs/cards.md).
func WithCards(service *cards.Service) LoopOption {
	return func(l *Loop) { l.cards = service }
}

// WithTimers enables the timer_create, timer_list, timer_cancel, timer_run and
// timer_discard tools.
func WithTimers(service *timers.Service) LoopOption {
	return func(l *Loop) { l.timers = service }
}

// ScheduleAccount is the bounded identity summary the chat agent may use to
// choose a channel account for a scheduled send.
type ScheduleAccount struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	SendAvailable bool   `json:"send_available"`
}

// WithScheduleSend supplies safe account discovery, the adapter's fixed send
// schema and the owner's saved time zone. Empty zone means UTC.
func WithScheduleSend(list func(context.Context) ([]ScheduleAccount, error), schema json.RawMessage, ownerZone func(context.Context) (string, error)) LoopOption {
	return func(l *Loop) {
		l.scheduleAccounts = list
		l.scheduleSchema = append(json.RawMessage(nil), schema...)
		l.scheduleOwnerZone = ownerZone
	}
}

// WithContextSummaries enables the last-resort pruning step: when nothing else
// fits, the oldest messages are replaced by a stored summary. The originals stay
// in the conversation and remain searchable by their turn references.
func WithContextSummaries(summarizer ctxprune.Summarizer, store ctxprune.SummaryStore) LoopOption {
	return func(l *Loop) { l.summarizer, l.summaries = summarizer, store }
}

// WithVoiceMode lets the chat agent speak: while active(conversationID) is
// true, text (the core's fixed voice instruction) is added to the request of
// the chat agent and counted in its context budget. Workers never receive it.
func WithVoiceMode(active func(conversationID string) bool, text string) LoopOption {
	return func(l *Loop) { l.voice, l.voiceText = active, text }
}

// WithVoiceTextFunc lets trusted code build the voice instruction for each
// turn, for example to add the expression tags of the chosen voice. It only
// takes effect together with WithVoiceMode, and an empty result keeps the
// fixed text.
func WithVoiceTextFunc(f func(ctx context.Context) string) LoopOption {
	return func(l *Loop) { l.voiceTextFor = f }
}

// WithAutopilot adds text (the core's fixed autopilot instruction) to the
// request of the chat agent while active(conversationID) is true, and counts it
// in the context budget. Workers never receive it.
func WithAutopilot(active func(conversationID string) bool, text string) LoopOption {
	return func(l *Loop) { l.autopilot, l.autopilotText = active, text }
}

// RecordSearcher searches the content fields of plugin records for the agent.
type RecordSearcher interface {
	// Available reports whether any plugin records can be searched at all.
	Available(ctx context.Context) bool
	Search(ctx context.Context, workspace, query string, offset, limit int, mode string) (recordsearch.Page, error)
	SearchItems(ctx context.Context, workspace, query string, offset, limit int, mode string) (recordsearch.Page, error)
}

// WithRecordSearch adds the plugin_data area to the chat agent's search tool.
func WithRecordSearch(r RecordSearcher) LoopOption {
	return func(l *Loop) { l.recordSearch = r }
}

// ReadingService reads web pages through the reading adapter for the chat
// agent. The adapter owns grants, fetching and the plugin call; the loop only
// frames the tools and their feedback.
type ReadingService interface {
	// Available reports whether any reading account could read right now.
	Available(ctx context.Context) bool
	// Fetch reads one address. An address without a grant returns an error
	// matching reading.ErrNoGrant after recording an approval request.
	Fetch(ctx context.Context, instanceID, rawURL string) (reading.FetchResult, error)
	// Read returns whole stored parts of one page.
	Read(ctx context.Context, instanceID, id string, start, count int) (reading.ReadResult, error)
}

// WithReading enables the web_fetch and web_read tools for the chat agent.
// Workers never see them.
func WithReading(service ReadingService) LoopOption {
	return func(l *Loop) { l.reading = service }
}

// LibraryReader gives the chat agent tool access to the user's Library. The
// chat tools use the global visible set; workspace links only organize files.
type LibraryReader interface {
	// LibraryAvailable reports whether the Library has any file at all.
	LibraryAvailable(ctx context.Context) bool
	Search(ctx context.Context, v library.Visible, query string, offset, limit int, mode string) (library.Page, error)
	SearchItems(ctx context.Context, v library.Visible, query string, offset, limit int, mode string) (library.Page, error)
	Read(ctx context.Context, v library.Visible, id string, start, count int) (library.ReadPage, error)
	// ReadLines returns a 1-based line range of a text file's original content.
	ReadLines(ctx context.Context, v library.Visible, id string, start, count int) (library.LinePage, error)
	ListForAgent(ctx context.Context, v library.Visible, offset, limit int) (library.ListPage, error)
}

// WithLibrary adds the library area to the chat agent's search tool and enables
// its read_library and list_library tools. It does not inject file text; selected
// workspace context is loaded separately by the loop.
func WithLibrary(r LibraryReader) LoopOption {
	return func(l *Loop) { l.library = r }
}

// MessageUserFunc opens the user chat for the agent's one message to the user
// in a run (the message_user tool): it stores the message in a fresh chat of
// the global chat list, records conversationID as that chat's origin and
// returns the new chat id. The application implements it; the loop only frames
// the tool, its once-per-run rule and its Back Office gate.
type MessageUserFunc func(ctx context.Context, conversationID, text string) (string, error)

// WithMessageUser enables the message_user tool. It is listed only in chats of
// the system-owned Back Office workspace and refuses a second call in the same
// run, so it takes effect only together with a working MessageUserFunc.
func WithMessageUser(send MessageUserFunc) LoopOption {
	return func(l *Loop) { l.messageUser = send }
}

// ArtifactSource reads one generated artifact for the save_artifact tool,
// scoped to the conversation the agent runs in: an artifact of a worker that
// was not started from that conversation is not found. artifacts.Store
// implements it.
type ArtifactSource interface {
	GetForConversation(ctx context.Context, conversationID, id string) (artifacts.Meta, []byte, error)
}

// WithArtifacts enables the save_artifact tool, which copies a generated image
// or audio file into the Library so it survives the chat. It takes effect only
// together with a Library writer.
func WithArtifacts(source ArtifactSource) LoopOption {
	return func(l *Loop) { l.artifacts = source }
}

// MailSearcher searches and reads received mail for the agent. The channel
// adapter is the implementation; it decides which accounts the agent may read.
type MailSearcher interface {
	// MailSearchAvailable reports whether any account's mail can be searched.
	MailSearchAvailable(ctx context.Context) bool
	SearchMail(ctx context.Context, query string, offset, limit int, mode string) (mailindex.Page, error)
	SearchMailItems(ctx context.Context, query string, offset, limit int, mode string) (mailindex.Page, error)
	// ListMessages returns recent received messages across every account the
	// agent may read, newest first.
	ListMessages(ctx context.Context, limit int) (mailindex.MessageList, error)
	// GetMessage returns one received message by id, but only when its account
	// is one the agent may read.
	GetMessage(ctx context.Context, id int64) (mailindex.MessageDetail, error)
}

// WithMailSearch adds the email area to the chat agent's search tool.
func WithMailSearch(m MailSearcher) LoopOption {
	return func(l *Loop) { l.mailSearch = m }
}

// Searcher finds content by meaning and keyword. The embedding service is one.
type Searcher interface {
	SearchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (embed.Page, error)
	MeaningChunkIDs(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, string, error)
}

// MeaningReporter is an optional part of a Searcher: it says whether meaning
// search can be used now. The embedding service is one.
type MeaningReporter interface {
	MeaningStatus(ctx context.Context) embed.MeaningStatus
}

var _ MeaningReporter = (*embed.Service)(nil)

// WithSearch makes result search use meaning as well as keywords.
func WithSearch(s Searcher) GatewayOption {
	return func(g *Gateway) { g.search = s }
}
