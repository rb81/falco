// Package calendar is Falco's calendar adapter. It runs a calendar plugin
// (any plugin whose metadata names this adapter) for each calendar instance and turns what the
// plugin returns into a small, fixed set of agent tools.
//
// The adapter, not the plugin and not the remote server, owns the tool list:
// operation names, descriptions and input schemas are defined in ops.go. An
// instance's access level (read, read_write or full, see pluginmeta) decides
// which of those tools exist for it. Choosing the level is the user's approval,
// so Sync records and approves exactly the tools the level allows and nothing
// else. Every call re-checks the level, so lowering access takes effect at once.
//
// Everything a calendar server sends back is untrusted. It is validated here
// and handed to workers framed as external data, never as instructions.
package calendar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"falco/internal/cards"
	"falco/internal/contacts"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

// Limits and defaults for calendar requests.
const (
	// Adapter is the adapter name used in plugin metadata and access levels.
	Adapter = "calendar"
	// DefaultCallTimeout bounds one calendar operation.
	DefaultCallTimeout = 45 * time.Second
	// DefaultMaxResultBytes bounds the text returned to a worker for one call.
	DefaultMaxResultBytes = 64 << 10
	// MaxArgsBytes bounds the arguments of one tool call.
	MaxArgsBytes = 32 << 10
)

// Errors returned by the adapter. Detail text from servers is bounded and
// never contains credentials.
var (
	// ErrAuth means the server rejected the credentials.
	ErrAuth = errors.New("calendar: authentication failed")
	// ErrNotFound means the calendar or event does not exist on the server.
	ErrNotFound = errors.New("calendar: not found")
	// ErrConflict means the event changed on the server since it was read.
	ErrConflict = errors.New("calendar: event changed on the server, read it again and retry")
	// ErrUnsupported means the server does not support the requested feature.
	ErrUnsupported = errors.New("calendar: not supported by this server")
	// ErrMalformed means the server reply broke the expected format or limits.
	ErrMalformed = errors.New("calendar: malformed server reply")
	// ErrServer means the server reported an error or was unreachable.
	ErrServer = errors.New("calendar: server error")
	// ErrRateLimited means the server refused the request because of rate limits.
	ErrRateLimited = errors.New("calendar: server rate limit reached")
	// ErrTimeout means the call exceeded its deadline.
	ErrTimeout = errors.New("calendar: call timed out")
	// ErrDisabled means the instance is disabled or its plugin is not approved.
	ErrDisabled = errors.New("calendar: instance is disabled or unapproved")
	// ErrNotCalendar means the instance does not belong to the calendar adapter.
	ErrNotCalendar = errors.New("calendar: instance is not a calendar")
	// ErrToolDenied means the tool is unknown or not allowed at the instance's access level.
	ErrToolDenied = errors.New("calendar: tool is not allowed at this access level")
	// ErrToolChanged means the approved tool no longer matches the request.
	ErrToolChanged = errors.New("calendar: tool definition changed since approval")
	// ErrInvalidArguments means the arguments do not match the tool's schema.
	ErrInvalidArguments = errors.New("calendar: invalid arguments")
	// ErrNotOrganizer means the event is organized by someone else, so the
	// adapter will not change its attendees or send invitations for it. It is
	// an authorization failure, not a bad-arguments failure.
	ErrNotOrganizer = errors.New("calendar: only the organizer can change the attendees of this event")
)

// Options tune a Client. Zero values select safe defaults.
type Options struct {
	CallTimeout    time.Duration
	MaxResultBytes int
	// Logger receives redacted plugin log lines; it may be nil.
	Logger pluginrt.Logger
	// HTTPClient overrides the egress transport (tests only); nil uses the default.
	HTTPClient pluginrt.HTTPTransport
	// Cards stores the cards a plugin returns with a reply (see docs/cards.md);
	// it may be nil, in which case cards are dropped.
	Cards *cards.Service
	// DB holds the settings, held actions and refresh cache. Without it the
	// calendar works as before but cannot invite attendees.
	DB *sql.DB
	// Contacts decides which attendees may be invited.
	Contacts *contacts.Store
	// Mailer sends invitations by email when the server does not; may be nil.
	Mailer Mailer
}

// Client runs calendar operations for stored plugin instances. It implements
// tooldispatch.Executor for calendar tools.
type Client struct {
	engine  pluginrt.Engine
	plugins *plugins.Store
	policy  *toolpolicy.Store
	opts    Options

	// syncMu serialises Sync so two changes to one instance cannot interleave
	// their "record then approve" steps.
	syncMu sync.Mutex
}

// New creates a Client. All arguments except opts are required.
func New(engine pluginrt.Engine, store *plugins.Store, policy *toolpolicy.Store, opts Options) *Client {
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.MaxResultBytes <= 0 {
		opts.MaxResultBytes = DefaultMaxResultBytes
	}
	return &Client{engine: engine, plugins: store, policy: policy, opts: opts}
}

// instance loads an instance and checks it belongs to the calendar adapter.
func (c *Client) instance(ctx context.Context, instanceID string) (plugins.Instance, error) {
	inst, err := c.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return plugins.Instance{}, err
	}
	p, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return plugins.Instance{}, err
	}
	if p.Adapter != Adapter {
		return plugins.Instance{}, ErrNotCalendar
	}
	return inst, nil
}

// invoke runs one plugin operation for an instance and returns the raw JSON
// output. The plugin gets the instance's non-secret settings; secret settings
// stay in the core and reach the plugin only through its declared secret
// bindings (for example an authorization header).
func (c *Client) invoke(ctx context.Context, inst plugins.Instance, op string, req map[string]any) ([]byte, error) {
	call, settings, err := c.plugins.RuntimeConfig(ctx, inst.ID)
	if err != nil {
		if errors.Is(err, plugins.ErrUnapproved) {
			return nil, ErrDisabled
		}
		if errors.Is(err, plugins.ErrOAuth) {
			return nil, ErrAuth
		}
		return nil, err
	}
	req["settings"] = settings
	call.Operation = op
	call.Request = req
	call.Limits = pluginrt.Limits{Timeout: c.opts.CallTimeout}
	call.State = pluginrt.NewMemoryStateStore()
	call.Logger = c.opts.Logger
	call.HTTPClient = c.opts.HTTPClient
	ctx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return cards.Extract(ctx, inst.PluginID, inst.PluginVersion, resp.Output), nil
}

// mapError converts a runtime or plugin error into one of the package errors,
// keeping a short bounded detail string from the plugin.
func mapError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, pluginrt.ErrTimeout) {
		return ErrTimeout
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	msg := err.Error()
	for _, k := range []struct {
		prefix string
		err    error
	}{
		{"cal_auth:", ErrAuth}, {"cal_not_found:", ErrNotFound}, {"cal_conflict:", ErrConflict},
		{"cal_unsupported:", ErrUnsupported}, {"cal_malformed:", ErrMalformed},
		{"cal_rate_limited:", ErrRateLimited}, {"cal_server:", ErrServer},
		{"cal_invalid:", ErrInvalidArguments},
	} {
		if i := strings.Index(msg, k.prefix); i >= 0 {
			return fmt.Errorf("%w: %s", k.err, boundedDetail(msg[i+len(k.prefix):]))
		}
	}
	if errors.Is(err, pluginrt.ErrOutputLimit) {
		return fmt.Errorf("%w: reply too large", ErrMalformed)
	}
	if errors.Is(err, pluginrt.ErrPermissionDenied) {
		return fmt.Errorf("%w: request blocked by egress policy", ErrServer)
	}
	return fmt.Errorf("%w: plugin failed: %s", ErrServer, boundedDetail(msg))
}

// boundedDetail makes a short one-line detail string.
func boundedDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "") + "..."
	}
	return s
}
