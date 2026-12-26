// Package mcpclient is Falco's MCP adapter. It runs the bundled mcp plugin for
// each MCP server instance, validates everything the server sends back, records
// discovered tools in the default-deny tool policy and executes approved tools.
//
// Server data is untrusted. Nothing here approves a tool: only an explicit user
// action through toolpolicy.Store does that.
// See docs/mcp.md.
package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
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

// Limits and defaults for requests to MCP servers.
const (
	// Adapter is the adapter name used in plugin metadata.
	Adapter = "mcp"
	// DefaultCallTimeout bounds one tool call.
	DefaultCallTimeout = 60 * time.Second
	// DefaultListTimeout bounds one discovery run.
	DefaultListTimeout = 30 * time.Second
	// DefaultMaxResultBytes bounds the text returned to a worker for one call.
	DefaultMaxResultBytes = 64 << 10
	// MaxArgsBytes bounds tool arguments sent to a server.
	MaxArgsBytes = 32 << 10
	maxPages     = 16
	maxTools     = 256
)

// Errors returned by the adapter. Detail text from servers is bounded and
// never contains credentials.
var (
	// ErrAuth means the server rejected or required credentials.
	ErrAuth = errors.New("mcpclient: server authentication failed")
	// ErrRateLimited means the server refused the request because of rate limits.
	ErrRateLimited = errors.New("mcpclient: server rate limit reached")
	// ErrTimeout means the call exceeded its deadline.
	ErrTimeout = errors.New("mcpclient: server call timed out")
	// ErrUnsupportedProtocol means the server speaks no protocol version we support.
	ErrUnsupportedProtocol = errors.New("mcpclient: unsupported MCP protocol behaviour")
	// ErrMalformed means the server reply broke the expected format or limits.
	ErrMalformed = errors.New("mcpclient: malformed server reply")
	// ErrServer means the server reported an error or was unreachable.
	ErrServer = errors.New("mcpclient: server error")
	// ErrServerDisabled means the instance is disabled or not approved.
	ErrServerDisabled = errors.New("mcpclient: server instance is disabled or unapproved")
	// ErrNotMCP means the instance does not belong to the mcp adapter.
	ErrNotMCP = errors.New("mcpclient: instance is not an MCP server")
	// ErrToolDenied means the tool is unknown or not approved.
	ErrToolDenied = errors.New("mcpclient: tool is not approved")
	// ErrToolChanged means the approved tool no longer matches the request.
	ErrToolChanged = errors.New("mcpclient: tool definition changed since approval")
	// ErrInvalidArguments means tool arguments are not a small JSON object.
	ErrInvalidArguments = errors.New("mcpclient: invalid tool arguments")
)

// Options tune a Client. Zero values select safe defaults.
type Options struct {
	CallTimeout    time.Duration
	ListTimeout    time.Duration
	MaxResultBytes int
	// Logger receives redacted plugin log lines; it may be nil.
	Logger pluginrt.Logger
	// HTTPClient overrides the egress transport (tests only); nil uses the default.
	HTTPClient pluginrt.HTTPTransport
	// Cards stores the cards a plugin returns with a reply (see docs/cards.md);
	// it may be nil, in which case cards are dropped.
	Cards *cards.Service
}

// Client runs MCP operations for stored plugin instances. It implements
// tooldispatch.Executor.
type Client struct {
	engine  pluginrt.Engine
	plugins *plugins.Store
	policy  *toolpolicy.Store
	opts    Options

	mu     sync.Mutex
	states map[string]*pluginrt.MemoryStateStore
}

// New creates a Client. All arguments except opts are required.
func New(engine pluginrt.Engine, store *plugins.Store, policy *toolpolicy.Store, opts Options) *Client {
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.ListTimeout <= 0 {
		opts.ListTimeout = DefaultListTimeout
	}
	if opts.MaxResultBytes <= 0 {
		opts.MaxResultBytes = DefaultMaxResultBytes
	}
	return &Client{engine: engine, plugins: store, policy: policy, opts: opts,
		states: map[string]*pluginrt.MemoryStateStore{}}
}

// stateFor returns the small in-memory state (negotiated protocol and session)
// kept for one instance between calls.
func (c *Client) stateFor(instanceID string) *pluginrt.MemoryStateStore {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.states[instanceID]
	if !ok {
		s = pluginrt.NewMemoryStateStore()
		c.states[instanceID] = s
	}
	return s
}

// invoke runs one plugin operation for an instance and returns the raw JSON
// output. It maps plugin and runtime failures to the package errors.
func (c *Client) invoke(ctx context.Context, instanceID, op string, req map[string]any, timeout time.Duration) (json.RawMessage, error) {
	inst, err := c.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	p, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return nil, err
	}
	if p.Adapter != Adapter {
		return nil, ErrNotMCP
	}
	call, settings, err := c.plugins.RuntimeConfig(ctx, instanceID)
	if err != nil {
		if errors.Is(err, plugins.ErrUnapproved) {
			return nil, ErrServerDisabled
		}
		return nil, err
	}
	hasKey := false
	for _, n := range inst.ConfiguredSecrets {
		if n == "api_key" {
			hasKey = true
		}
	}
	// Only the server URL and the custom header shapes go to the plugin;
	// secrets never do — the runtime injects their values into the bound
	// headers. The header list is instance data from a user-pasted
	// configuration, validated by ParseHeaderEntries before it reaches the
	// plugin, and named by the plugin's own header binding declaration.
	pluginSettings := map[string]any{"server_url": settings["server_url"]}
	for _, hb := range p.Meta.Permissions.HeaderBindings {
		raw, _ := settings[hb.FromSetting].(string)
		entries, err := plugins.ParseHeaderEntries(raw)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			continue
		}
		list := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			m := map[string]any{"header": e.Header}
			if e.Secret != "" {
				m["secret"], m["prefix"], m["suffix"] = e.Secret, e.Prefix, e.Suffix
			} else {
				m["value"] = e.Value
			}
			list = append(list, m)
		}
		pluginSettings["headers"] = list
	}
	req["settings"] = pluginSettings
	req["has_api_key"] = hasKey
	call.Operation = op
	call.Request = req
	call.Limits = pluginrt.Limits{Timeout: timeout}
	call.State = c.stateFor(instanceID)
	call.Logger = c.opts.Logger
	call.HTTPClient = c.opts.HTTPClient
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return cards.Extract(ctx, inst.PluginID, inst.PluginVersion, resp.Output), nil
}

// mapError converts a runtime error into one of the package errors, keeping a
// short bounded detail string from the plugin.
func mapError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, pluginrt.ErrTimeout) {
		return ErrTimeout
	}
	msg := err.Error()
	for _, k := range []struct {
		prefix string
		err    error
	}{
		{"mcp_auth:", ErrAuth}, {"mcp_rate_limited:", ErrRateLimited},
		{"mcp_protocol:", ErrUnsupportedProtocol}, {"mcp_malformed:", ErrMalformed},
		{"mcp_server:", ErrServer},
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

// decodeStrict decodes JSON into v and rejects unknown fields and trailing data.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: trailing data", ErrMalformed)
	}
	return nil
}
