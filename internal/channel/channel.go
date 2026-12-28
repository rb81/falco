// Package channel is Falco's communication adapter. It runs a channel plugin
// (any plugin whose metadata names this adapter) and gives every channel the
// same rules, whatever the provider.
//
// The adapter owns the standard shape of a message (recipients with a name,
// an identifier and a role; a subject; a body), the contact book, the message
// log and the approval rules. A plugin only delivers: it receives a validated
// request and returns a result. Provider-specific features are declared by the
// plugin as "actions"; the adapter builds their schema, checks their input and
// access class, and passes them through without interpreting them.
//
// Safety rules enforced here, not in plugins:
//   - A message to anyone who is not an approved contact is held for the user.
//   - A blocked contact is never messaged.
//   - Sending needs the instance's "send" access level, checked on every call.
//   - A send whose outcome is unknown is marked uncertain and never retried
//     automatically, so nobody is messaged twice by accident.
//   - Everything a channel returns is untrusted and framed as such, including
//     error text that quotes a provider.
package channel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"falco/internal/cards"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

// Limits and defaults.
const (
	// Adapter is the adapter name used in plugin metadata and access levels.
	Adapter = "channel"
	// DefaultCallTimeout bounds one channel operation.
	DefaultCallTimeout = 60 * time.Second
	// DefaultMaxResultBytes bounds the text returned to a worker for one call.
	DefaultMaxResultBytes = 64 << 10
	// MaxArgsBytes bounds the arguments of one tool call.
	MaxArgsBytes = 256 << 10
)

// Errors returned by the adapter.
var (
	ErrAuth             = errors.New("channel: authentication failed")
	ErrRejected         = errors.New("channel: the provider rejected the message or a recipient")
	ErrUnsupported      = errors.New("channel: not supported by this provider")
	ErrMalformed        = errors.New("channel: malformed provider reply")
	ErrServer           = errors.New("channel: provider error")
	ErrRateLimited      = errors.New("channel: provider rate limit reached")
	ErrTimeout          = errors.New("channel: call timed out")
	ErrUncertain        = errors.New("channel: delivery is uncertain")
	ErrDisabled         = errors.New("channel: instance is disabled or unapproved")
	ErrNotChannel       = errors.New("channel: instance is not a channel")
	ErrToolDenied       = errors.New("channel: tool is not allowed at this access level")
	ErrToolChanged      = errors.New("channel: tool definition changed since approval")
	ErrInvalidArguments = errors.New("channel: invalid arguments")
	ErrBlocked          = errors.New("channel: a recipient is blocked")
	ErrNotReleasable    = errors.New("channel: message cannot be released")
)

// Options tune a Client. Zero values select safe defaults.
type Options struct {
	CallTimeout    time.Duration
	MaxResultBytes int
	// Logger receives redacted plugin log lines; it may be nil.
	Logger pluginrt.Logger
	// Dialer replaces the egress dialer for sockets (tests only).
	Dialer pluginrt.SocketDialer
	// HTTPClient overrides the egress transport (tests only).
	HTTPClient pluginrt.HTTPTransport
	// Cards stores the cards a plugin returns with a reply (see docs/cards.md);
	// it may be nil, in which case cards are dropped.
	Cards *cards.Service
	// Judge checks inbound messages. Without it every inbound message is
	// quarantined, because nothing could vouch for it.
	Judge Judge
	// Notify tells the agent side that a message arrived, with a short title
	// for the chat and the stored message id, so the chat it opens can be
	// linked back to the message. Neither title nor text may carry
	// sender-chosen text. It is a best-effort fallback when NotifyTx is nil.
	Notify func(ctx context.Context, title, text string, messageID int64) error
	// NotifyTx writes the inbound trigger using only tx and returns the chat
	// id to wake. An error rolls back acceptance and indexing as well.
	NotifyTx func(ctx context.Context, tx *sql.Tx, title, text string, messageID int64) (string, error)
	// Wake is called with the trigger's chat id only after a successful commit.
	Wake func(conversationID string)
	// Search finds indexed mail for SearchMail. Without it mail search is off.
	Search MailSearcher
	// Files resolves typed references to original bytes; nil refuses attachments.
	Files FileResolver
}

// Client runs channel operations for stored plugin instances. It implements
// tooldispatch.Executor for channel tools.
type Client struct {
	engine  pluginrt.Engine
	plugins *plugins.Store
	policy  *toolpolicy.Store
	store   *Store
	opts    Options

	// syncMu serialises Sync so two changes cannot interleave record-then-approve.
	syncMu sync.Mutex
}

// ScheduleAccount is the safe account summary used when a scheduled send is
// composed. It deliberately omits settings, secrets and contact data.
type ScheduleAccount struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	SendAvailable bool   `json:"send_available"`
}

// New creates a Client. All arguments except opts are required.
func New(engine pluginrt.Engine, store *plugins.Store, policy *toolpolicy.Store, records *Store, opts Options) *Client {
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.MaxResultBytes <= 0 {
		opts.MaxResultBytes = DefaultMaxResultBytes
	}
	return &Client{engine: engine, plugins: store, policy: policy, store: records, opts: opts}
}

// Records returns the contact and message store.
func (c *Client) Records() *Store { return c.store }

// SetFiles wires the shared file resolver before the client starts serving calls.
func (c *Client) SetFiles(files FileResolver) { c.opts.Files = files }

// instance loads an instance and its plugin, checking it is a channel.
func (c *Client) instance(ctx context.Context, instanceID string) (plugins.Instance, plugins.Plugin, error) {
	inst, err := c.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return plugins.Instance{}, plugins.Plugin{}, err
	}
	p, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return plugins.Instance{}, plugins.Plugin{}, err
	}
	if p.Adapter != Adapter {
		return plugins.Instance{}, plugins.Plugin{}, ErrNotChannel
	}
	return inst, p, nil
}

// invoke runs one plugin operation and returns its raw JSON output.
func (c *Client) invoke(ctx context.Context, inst plugins.Instance, op string, req map[string]any) ([]byte, error) {
	return c.invokeFor(ctx, inst, op, req, c.opts.CallTimeout)
}

// invokeFor is invoke with its own time limit, for calls that wait for news.
func (c *Client) invokeFor(ctx context.Context, inst plugins.Instance, op string, req map[string]any, timeout time.Duration) ([]byte, error) {
	return c.invokeWithFiles(ctx, inst, op, req, timeout, nil)
}

// invokeWithFiles binds approved bytes to this call only, never plugin state.
func (c *Client) invokeWithFiles(ctx context.Context, inst plugins.Instance, op string, req map[string]any, timeout time.Duration, files map[string][]byte) ([]byte, error) {
	call, settings, err := c.plugins.RuntimeConfig(ctx, inst.ID)
	if err != nil {
		if errors.Is(err, plugins.ErrUnapproved) {
			current, stateErr := c.plugins.GetInstance(ctx, inst.ID)
			switch {
			case errors.Is(stateErr, plugins.ErrNotFound):
				return nil, ErrDisabled
			case stateErr != nil:
				return nil, stateErr
			case !current.Enabled:
				return nil, ErrDisabled
			default:
				return nil, ErrToolDenied
			}
		}
		return nil, err
	}
	// A concurrent upgrade must not receive files validated for another build.
	if len(files) > 0 && sha256.Sum256([]byte(call.Code)) != inst.PluginDigest {
		return nil, ErrToolChanged
	}
	req["settings"] = settings
	call.Operation = op
	call.Request = req
	call.Limits = pluginrt.Limits{Timeout: timeout}
	call.State = pluginrt.NewMemoryStateStore()
	call.Logger = c.opts.Logger
	call.HTTPClient = c.opts.HTTPClient
	call.Dialer = c.opts.Dialer
	call.AttachmentData = files
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return cards.Extract(ctx, inst.PluginID, inst.PluginVersion, resp.Output), nil
}

// mapError converts a runtime or plugin error into a package error. Plugins
// signal outcomes with a prefix, so the adapter never parses provider text.
func mapError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, pluginrt.ErrTimeout) {
		return ErrTimeout
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	msg := err.Error()
	// Later tags can be quoted provider text, not the plugin's actual outcome.
	first := len(msg)
	var outcome error
	var detail string
	for _, k := range []struct {
		prefix string
		err    error
	}{
		{"chan_auth:", ErrAuth}, {"chan_rejected:", ErrRejected}, {"chan_unsupported:", ErrUnsupported},
		{"chan_malformed:", ErrMalformed}, {"chan_rate_limited:", ErrRateLimited}, {"chan_server:", ErrServer},
		{"chan_uncertain:", ErrUncertain}, {"chan_invalid:", ErrInvalidArguments},
	} {
		if i := strings.Index(msg, k.prefix); i >= 0 && i < first {
			first, outcome, detail = i, k.err, msg[i+len(k.prefix):]
		}
	}
	if outcome != nil {
		return externalError{fmt.Errorf("%w: %s", outcome, boundedDetail(detail))}
	}
	if errors.Is(err, pluginrt.ErrOutputLimit) {
		return fmt.Errorf("%w: reply too large", ErrMalformed)
	}
	if errors.Is(err, pluginrt.ErrPermissionDenied) {
		return fmt.Errorf("%w: connection blocked by egress policy", ErrServer)
	}
	return externalError{fmt.Errorf("%w: plugin failed: %s", ErrServer, boundedDetail(msg))}
}

// externalError marks an error whose message quotes bounded text from outside
// Falco: provider words after a chan_* prefix, or a raw plugin failure.
// Execute frames these errors like it frames results, so outside words always
// reach the worker marked as untrusted data. The full detail stays in the
// message log and call log for the user.
type externalError struct{ err error }

func (e externalError) Error() string { return e.err.Error() }
func (e externalError) Unwrap() error { return e.err }

// boundedDetail makes a short one-line detail string.
func boundedDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "") + "..."
	}
	return s
}
