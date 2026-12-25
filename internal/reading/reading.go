// Package reading is Falco's web-reading adapter. It lets the agent read web
// pages through a reading plugin (any plugin whose metadata names this
// adapter): the adapter validates the address, checks that the owner approved
// it for this instance, fetches it through the egress layer and hands the
// reply to the plugin, which turns it into text and stores it in its records.
//
// The adapter, not the plugin, owns the network gate and the tool list: the
// fixed operations (fetch, read) and the agent tools built on them are defined
// here, every address needs an explicit per-instance grant, and the egress
// layer re-vets every request. A plugin never gets network helpers, secrets or
// destinations of its own — it only parses what the adapter fetched and keeps
// what it extracted. Removing the plugin or the instance removes the tools,
// the grants and the stored pages with it.
package reading

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"falco/internal/httpegress"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
)

// Limits and defaults for reading requests.
const (
	// Adapter is the adapter name used in plugin metadata and access levels.
	Adapter = "reading"
	// DefaultCallTimeout bounds one plugin operation.
	DefaultCallTimeout = 45 * time.Second
	// DefaultMaxFetchBytes bounds one fetched response body.
	DefaultMaxFetchBytes = 512 << 10
	// DefaultMaxReadBytes bounds the text one read operation returns.
	DefaultMaxReadBytes = 128 << 10
	// MaxReadParts bounds the parts one read operation returns.
	MaxReadParts = 16
	// MaxRedirects bounds the redirect hops one fetch follows. Every hop is
	// grant-checked and egress-vetted like the first request.
	MaxRedirects = 5
)

// Fixed plugin operations. The adapter calls these on the plugin; their names
// and request shapes are the adapter's, never the plugin's.
const (
	// OpFetch hands a fetched reply to the plugin: it extracts the text,
	// stores it in its records and returns the page summary.
	OpFetch = "fetch"
	// OpRead returns whole stored parts of one page within a byte budget.
	OpRead = "read"
)

// Errors returned by the adapter. Detail text is bounded and never contains
// credentials.
var (
	// ErrDisabled means no reading instance is enabled and approved.
	ErrDisabled = errors.New("reading: no reading account is enabled and approved")
	// ErrNotReading means the instance does not belong to the reading adapter.
	ErrNotReading = errors.New("reading: instance is not a reading account")
	// ErrAmbiguous means several reading instances exist and none was chosen.
	ErrAmbiguous = errors.New("reading: several reading accounts exist; pass instance_id")
	// ErrInvalidURL means the address is not acceptable.
	ErrInvalidURL = errors.New("reading: invalid address")
	// ErrNoGrant means the owner has not approved this address for the instance.
	ErrNoGrant = errors.New("reading: address needs the owner's approval")
	// ErrTooLarge means the page or the reply exceeds its byte limit.
	ErrTooLarge = errors.New("reading: too large")
	// ErrRedirect means a redirect could not be followed: too many hops or an
	// unresolvable target. A redirect to an address without a grant is not
	// this error — it records an approval request for the target instead.
	ErrRedirect = errors.New("reading: redirect could not be followed")
	// ErrFetch means the request could not be made or the server failed.
	ErrFetch = errors.New("reading: fetch failed")
	// ErrUnsupported means the reply is not readable text.
	ErrUnsupported = errors.New("reading: unsupported content")
	// ErrNotFound means the page id or grant does not exist.
	ErrNotFound = errors.New("reading: not found")
	// ErrConflict means the request was already decided.
	ErrConflict = errors.New("reading: conflict")
	// ErrInvalidArguments means the arguments do not match the operation.
	ErrInvalidArguments = errors.New("reading: invalid arguments")
	// ErrPlugin means the plugin failed or broke the output contract.
	ErrPlugin = errors.New("reading: plugin failed")
	// ErrDeclined means the owner rejected the address request while the
	// fetch was waiting for the decision.
	ErrDeclined = errors.New("reading: the owner declined to read this address")
	// ErrApprovalTimeout means the owner did not decide within the wait.
	ErrApprovalTimeout = errors.New("reading: the approval wait timed out")
)

// DefaultApprovalWait bounds how long one fetch waits for the owner's
// decision before returning feedback. The run's context can cancel it
// earlier (a stopped chat stops the wait).
const DefaultApprovalWait = 5 * time.Minute

// ApprovalNeededError reports that an address needs the owner's approval. It
// matches ErrNoGrant and carries what the agent and the Review page need.
type ApprovalNeededError struct {
	URL       string
	Host      string
	Port      uint16
	RequestID int64
}

func (e *ApprovalNeededError) Error() string {
	return fmt.Sprintf("reading %s needs the owner's approval first; a request is waiting in the Review page — the owner can approve this page or the whole site, then the fetch can be retried", e.URL)
}

// Is matches ErrNoGrant.
func (e *ApprovalNeededError) Is(target error) bool { return target == ErrNoGrant }

// RedirectError reports a redirect with its target, so the agent can ask for
// the new address instead. It matches ErrRedirect.
type RedirectError struct{ Location string }

func (e *RedirectError) Error() string { return fmt.Sprintf("%s (to %s)", ErrRedirect, e.Location) }

// Is matches ErrRedirect.
func (e *RedirectError) Is(target error) bool { return target == ErrRedirect }

// FetchResponse is one fetched reply, before the plugin sees it.
type FetchResponse struct {
	Status      int
	ContentType string
	Body        []byte
}

// Options tune a Client. Zero values select safe defaults.
type Options struct {
	CallTimeout   time.Duration
	MaxFetchBytes int
	MaxReadBytes  int
	// Logger receives redacted plugin log lines; it may be nil.
	Logger pluginrt.Logger
	// DB holds the grants and requests. Without it no address can be read.
	DB *sql.DB
	// ApprovalWait bounds how long a fetch waits for the owner's decision
	// (default DefaultApprovalWait). Tests shorten it.
	ApprovalWait time.Duration
	// FetchURL overrides the egress fetch (tests only); nil uses httpegress.
	FetchURL func(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error)
}

// Client runs reading operations for stored plugin instances.
type Client struct {
	engine  pluginrt.Engine
	plugins *plugins.Store
	opts    Options

	// waitMu guards waiters: fetches blocked on an approval decision, keyed
	// by request id. DecideRequest wakes them with the decision.
	waitMu  sync.Mutex
	waiters map[int64][]chan string
}

// New creates a Client. All arguments except opts are required.
func New(engine pluginrt.Engine, store *plugins.Store, opts Options) *Client {
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.MaxFetchBytes <= 0 {
		opts.MaxFetchBytes = DefaultMaxFetchBytes
	}
	if opts.MaxReadBytes <= 0 {
		opts.MaxReadBytes = DefaultMaxReadBytes
	}
	if opts.ApprovalWait <= 0 {
		opts.ApprovalWait = DefaultApprovalWait
	}
	return &Client{engine: engine, plugins: store, opts: opts, waiters: map[int64][]chan string{}}
}

// waitDecision blocks until the owner decides the request (or the wait times
// out or the run is cancelled), returning the decision ("approved" or
// "rejected"). The waiter is always unregistered before returning.
func (c *Client) waitDecision(ctx context.Context, requestID int64) (string, error) {
	ch := make(chan string, 1)
	c.waitMu.Lock()
	c.waiters[requestID] = append(c.waiters[requestID], ch)
	c.waitMu.Unlock()
	defer func() {
		c.waitMu.Lock()
		list := c.waiters[requestID]
		for i, w := range list {
			if w == ch {
				c.waiters[requestID] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(c.waiters[requestID]) == 0 {
			delete(c.waiters, requestID)
		}
		c.waitMu.Unlock()
	}()
	timer := time.NewTimer(c.opts.ApprovalWait)
	defer timer.Stop()
	select {
	case decision := <-ch:
		return decision, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "", ErrApprovalTimeout
	}
}

// notifyDecision wakes every fetch waiting on the request with the decision.
func (c *Client) notifyDecision(requestID int64, decision string) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	for _, ch := range c.waiters[requestID] {
		select {
		case ch <- decision:
		default:
		}
	}
}

// FetchResult is what the agent gets back from a successful fetch: the stored
// page's summary, with an excerpt to start reading.
type FetchResult struct {
	InstanceID   string `json:"instance_id"`
	InstanceName string `json:"instance_name"`
	ID           string `json:"id"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	Chars        int    `json:"chars"`
	Parts        int    `json:"parts"`
	Excerpt      string `json:"excerpt"`
}

// ReadPart is one whole stored part of a page.
type ReadPart struct {
	Part int    `json:"part"`
	Text string `json:"text"`
}

// ReadResult is what the agent gets back from a read: whole parts of one page.
type ReadResult struct {
	InstanceID   string     `json:"instance_id"`
	InstanceName string     `json:"instance_name"`
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	URL          string     `json:"url"`
	Start        int        `json:"start"`
	Count        int        `json:"count"`
	TotalParts   int        `json:"total_parts"`
	Parts        []ReadPart `json:"parts"`
}

// Available reports whether any reading instance could read right now, so the
// agent only gets the tools when they can do something.
func (c *Client) Available(ctx context.Context) bool {
	_, err := c.resolveInstance(ctx, "")
	return err == nil
}

// DefaultInstance returns the one reading instance the agent uses when no
// instance is named: the single enabled and approved reading account. Feature
// plugins have exactly one (hidden) instance, so this is the scraper itself.
func (c *Client) DefaultInstance(ctx context.Context) (plugins.Instance, error) {
	return c.resolveInstance(ctx, "")
}

// SettingsInstance returns the one instance of the installed reading plugin
// for the settings page, regardless of enabled or approval state, so the page
// can show a disabled scraper and switch it back on. It errors when no
// reading plugin is installed or several instances exist. Fetching never uses
// this: resolveInstance keeps the enabled and approved checks for that.
func (c *Client) SettingsInstance(ctx context.Context) (plugins.Instance, error) {
	list, err := c.plugins.ListInstances(ctx)
	if err != nil {
		return plugins.Instance{}, err
	}
	var found []plugins.Instance
	for _, inst := range list {
		p, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
		if err != nil {
			return plugins.Instance{}, err
		}
		if p.Adapter == Adapter {
			found = append(found, inst)
		}
	}
	if len(found) == 0 {
		return plugins.Instance{}, ErrDisabled
	}
	if len(found) > 1 {
		return plugins.Instance{}, ErrAmbiguous
	}
	return found[0], nil
}

// resolveInstance picks the instance: the given one, or the single enabled and
// approved reading instance when none is named.
func (c *Client) resolveInstance(ctx context.Context, instanceID string) (plugins.Instance, error) {
	if instanceID != "" {
		inst, err := c.plugins.GetInstance(ctx, instanceID)
		if err != nil {
			return plugins.Instance{}, err
		}
		p, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
		if err != nil {
			return plugins.Instance{}, err
		}
		if p.Adapter != Adapter {
			return plugins.Instance{}, ErrNotReading
		}
		if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
			return plugins.Instance{}, ErrDisabled
		}
		return inst, nil
	}
	list, err := c.plugins.ListInstances(ctx)
	if err != nil {
		return plugins.Instance{}, err
	}
	var found []plugins.Instance
	for _, inst := range list {
		if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
			continue
		}
		p, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
		if err != nil {
			return plugins.Instance{}, err
		}
		if p.Adapter == Adapter {
			found = append(found, inst)
		}
	}
	if len(found) == 0 {
		return plugins.Instance{}, ErrDisabled
	}
	if len(found) > 1 {
		ids := make([]string, 0, len(found))
		for _, inst := range found {
			ids = append(ids, inst.ID)
		}
		return plugins.Instance{}, fmt.Errorf("%w (one of: %s)", ErrAmbiguous, strings.Join(ids, ", "))
	}
	return found[0], nil
}

// Fetch reads one address through an instance: it checks the grant, fetches
// through the egress layer and runs the plugin's fetch operation. An address
// without a grant records a pending request and returns an ApprovalNeededError.
// Redirects are followed hop by hop: each target is normalized and
// grant-checked like the first address, so a redirect within an approved host
// follows automatically while a redirect to a new address records an approval
// request for that target and stops.
func (c *Client) Fetch(ctx context.Context, instanceID, rawURL string) (FetchResult, error) {
	inst, err := c.resolveInstance(ctx, instanceID)
	if err != nil {
		return FetchResult{}, err
	}
	u, err := NormalizeURL(rawURL, inst.ApprovedHTTPInsecure)
	if err != nil {
		return FetchResult{}, fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	for hops := 0; ; hops++ {
		if hops > MaxRedirects {
			return FetchResult{}, fmt.Errorf("%w: more than %d redirects", ErrRedirect, MaxRedirects)
		}
		if _, ok, err := c.checkGrant(ctx, inst.ID, u); err != nil {
			return FetchResult{}, err
		} else if !ok {
			// No grant yet: record the request and wait for the owner's
			// decision, like a held message waits for its release. On
			// approval the grant exists and the loop continues into the
			// fetch; on rejection the agent gets plain feedback.
			req, rerr := c.requestApproval(ctx, inst.ID, u)
			if rerr != nil {
				return FetchResult{}, rerr
			}
			decision, werr := c.waitDecision(ctx, req.ID)
			if errors.Is(werr, ErrApprovalTimeout) {
				return FetchResult{}, &ApprovalNeededError{URL: u.String(), Host: u.Host, Port: u.Port, RequestID: req.ID}
			}
			if werr != nil {
				return FetchResult{}, werr
			}
			if decision != StatusApproved {
				return FetchResult{}, fmt.Errorf("%w: %s", ErrDeclined, u.String())
			}
			continue // approved: the grant check above now passes
		}
		resp, err := c.fetchURL(ctx, inst, u)
		var redirect *RedirectError
		if errors.As(err, &redirect) {
			next, nerr := NormalizeURL(resolveRedirect(u, redirect.Location), inst.ApprovedHTTPInsecure)
			if nerr != nil {
				return FetchResult{}, fmt.Errorf("%w: redirect target: %v", ErrRedirect, nerr)
			}
			u = next
			continue
		}
		if err != nil {
			return FetchResult{}, err
		}
		if resp.Status < 200 || resp.Status > 299 {
			return FetchResult{}, fmt.Errorf("%w: the server answered status %d", ErrFetch, resp.Status)
		}
		if len(resp.Body) > c.opts.MaxFetchBytes {
			return FetchResult{}, fmt.Errorf("%w: the page is larger than %d bytes", ErrTooLarge, c.opts.MaxFetchBytes)
		}
		if !utf8.Valid(resp.Body) {
			return FetchResult{}, fmt.Errorf("%w: the reply is not valid text", ErrUnsupported)
		}
		if !readableContentType(resp.ContentType) {
			return FetchResult{}, fmt.Errorf("%w: content type %q is not readable text", ErrUnsupported, contentTypeBase(resp.ContentType))
		}
		out, err := c.invoke(ctx, inst, OpFetch, map[string]any{
			"url":          u.String(),
			"status":       resp.Status,
			"content_type": contentTypeBase(resp.ContentType),
			"body":         string(resp.Body),
		})
		if err != nil {
			return FetchResult{}, err
		}
		var parsed struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			URL     string `json:"url"`
			Chars   int    `json:"chars"`
			Parts   int    `json:"parts"`
			Excerpt string `json:"excerpt"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			return FetchResult{}, fmt.Errorf("%w: malformed fetch reply", ErrPlugin)
		}
		if parsed.ID == "" || len(parsed.ID) > 256 || len(parsed.Title) > 500 || len(parsed.Excerpt) > 4000 ||
			parsed.Parts < 1 || parsed.Parts > 10000 || parsed.Chars < 0 {
			return FetchResult{}, fmt.Errorf("%w: fetch reply breaks the output contract", ErrPlugin)
		}
		return FetchResult{
			InstanceID: inst.ID, InstanceName: inst.Name,
			ID: parsed.ID, Title: parsed.Title, URL: parsed.URL,
			Chars: parsed.Chars, Parts: parsed.Parts, Excerpt: parsed.Excerpt,
		}, nil
	}
}

// resolveRedirect resolves a redirect Location against the address that
// produced it, so relative locations ("/page", "../x") work.
func resolveRedirect(base canonicalURL, location string) string {
	b, err := url.Parse(base.String())
	if err != nil {
		return location
	}
	ref, err := url.Parse(location)
	if err != nil {
		return location
	}
	return b.ResolveReference(ref).String()
}

// Read returns whole stored parts of one page, within the adapter's byte
// budget. The plugin fills parts until the budget runs out and says how many
// parts the page has in total, so nothing is ever cut mid-part.
func (c *Client) Read(ctx context.Context, instanceID, id string, start, count int) (ReadResult, error) {
	inst, err := c.resolveInstance(ctx, instanceID)
	if err != nil {
		return ReadResult{}, err
	}
	if id == "" || len(id) > 256 || !utf8.ValidString(id) || strings.ContainsAny(id, "/\x00") {
		return ReadResult{}, fmt.Errorf("%w: bad page id", ErrInvalidArguments)
	}
	if start < 1 {
		start = 1
	}
	if count <= 0 {
		count = 4
	}
	if count > MaxReadParts {
		count = MaxReadParts
	}
	out, err := c.invoke(ctx, inst, OpRead, map[string]any{
		"id":        id,
		"start":     start,
		"count":     count,
		"max_bytes": c.opts.MaxReadBytes,
	})
	if err != nil {
		return ReadResult{}, err
	}
	var parsed struct {
		Title      string `json:"title"`
		URL        string `json:"url"`
		TotalParts int    `json:"total_parts"`
		Parts      []struct {
			Part int    `json:"part"`
			Text string `json:"text"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return ReadResult{}, fmt.Errorf("%w: malformed read reply", ErrPlugin)
	}
	if parsed.TotalParts < 0 || parsed.TotalParts > 10000 || len(parsed.Parts) > count || len(parsed.Title) > 500 {
		return ReadResult{}, fmt.Errorf("%w: read reply breaks the output contract", ErrPlugin)
	}
	total := 0
	parts := make([]ReadPart, 0, len(parsed.Parts))
	for _, p := range parsed.Parts {
		if p.Part < 1 || len(p.Text) > 64<<10 {
			return ReadResult{}, fmt.Errorf("%w: read reply breaks the output contract", ErrPlugin)
		}
		total += len(p.Text)
		parts = append(parts, ReadPart{Part: p.Part, Text: p.Text})
	}
	if total > c.opts.MaxReadBytes {
		return ReadResult{}, fmt.Errorf("%w: read reply exceeds the byte budget", ErrPlugin)
	}
	return ReadResult{
		InstanceID: inst.ID, InstanceName: inst.Name,
		ID: id, Title: parsed.Title, URL: parsed.URL,
		Start: start, Count: count, TotalParts: parsed.TotalParts, Parts: parts,
	}, nil
}

// fetchURL makes the one approved GET through the egress layer. The client is
// built per call from the single approved destination, so a grant takes effect
// immediately and a revoke stops the next call.
func (c *Client) fetchURL(ctx context.Context, inst plugins.Instance, u canonicalURL) (FetchResponse, error) {
	if c.opts.FetchURL != nil {
		return c.opts.FetchURL(ctx, inst, u)
	}
	client, err := httpegress.NewWithOptions(
		[]httpegress.Destination{{Hostname: u.Host, Port: u.Port}},
		httpegress.Options{
			AllowPrivate:      inst.ApprovedPrivateNet,
			AllowInsecureHTTP: inst.ApprovedHTTPInsecure,
			MaxStreamBytes:    c.opts.MaxFetchBytes,
		},
	)
	if err != nil {
		return FetchResponse{}, fmt.Errorf("%w: address not allowed: %v", ErrFetch, err)
	}
	stream, err := client.DoStream(ctx, httpegress.Request{
		Method: http.MethodGet,
		URL:    u.String(),
		Headers: http.Header{
			"User-Agent":      {"Falco/1.0 (personal agent)"},
			"Accept":          {"text/html, text/plain, text/markdown, application/xhtml+xml;q=0.9, */*;q=0.1"},
			"Accept-Encoding": {"identity"},
		},
	})
	if err != nil {
		var redirect *httpegress.RedirectError
		if errors.As(err, &redirect) {
			return FetchResponse{}, &RedirectError{Location: redirect.Location}
		}
		if errors.Is(err, httpegress.ErrTooLarge) {
			return FetchResponse{}, fmt.Errorf("%w: the page is larger than %d bytes", ErrTooLarge, c.opts.MaxFetchBytes)
		}
		return FetchResponse{}, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	defer stream.Body.Close()
	body, err := io.ReadAll(stream.Body)
	if err != nil {
		if errors.Is(err, httpegress.ErrTooLarge) {
			return FetchResponse{}, fmt.Errorf("%w: the page is larger than %d bytes", ErrTooLarge, c.opts.MaxFetchBytes)
		}
		return FetchResponse{}, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	return FetchResponse{Status: stream.StatusCode, ContentType: stream.Headers.Get("Content-Type"), Body: body}, nil
}

// readableContentType reports whether a content type is text the plugin may
// parse. Anything else is refused before it reaches the plugin.
func readableContentType(contentType string) bool {
	base := contentTypeBase(contentType)
	if strings.HasPrefix(base, "text/") {
		return true
	}
	switch base {
	case "application/xhtml+xml", "application/json", "application/xml",
		"application/rss+xml", "application/atom+xml", "application/markdown":
		return true
	}
	return false
}

// contentTypeBase cuts a content type down to its base, without parameters.
func contentTypeBase(contentType string) string {
	base, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(base))
}

// invoke runs one plugin operation for an instance and returns the raw JSON
// output. The plugin gets the instance's non-secret settings; it has no
// network helpers, so the only way data reaches it is this request.
func (c *Client) invoke(ctx context.Context, inst plugins.Instance, op string, req map[string]any) ([]byte, error) {
	call, settings, err := c.plugins.RuntimeConfig(ctx, inst.ID)
	if err != nil {
		if errors.Is(err, plugins.ErrUnapproved) {
			return nil, ErrDisabled
		}
		return nil, err
	}
	req["settings"] = settings
	call.Operation = op
	call.Request = req
	call.Limits = pluginrt.Limits{Timeout: c.opts.CallTimeout}
	call.State = pluginrt.NewMemoryStateStore()
	call.Logger = c.opts.Logger
	ctx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	resp, err := c.engine.Call(ctx, call)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return resp.Output, nil
}

// mapError converts a runtime or plugin error into one of the package errors,
// keeping a short bounded detail string from the plugin.
func mapError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, pluginrt.ErrTimeout) {
		return fmt.Errorf("%w: call timed out", ErrFetch)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	msg := err.Error()
	for _, k := range []struct {
		prefix string
		err    error
	}{
		{"read_invalid:", ErrInvalidArguments},
		{"read_unsupported:", ErrUnsupported},
		{"read_not_found:", ErrNotFound},
	} {
		if i := strings.Index(msg, k.prefix); i >= 0 {
			return fmt.Errorf("%w: %s", k.err, boundedDetail(msg[i+len(k.prefix):]))
		}
	}
	if errors.Is(err, pluginrt.ErrOutputLimit) {
		return fmt.Errorf("%w: reply too large", ErrPlugin)
	}
	return fmt.Errorf("%w: %s", ErrPlugin, boundedDetail(msg))
}

// boundedDetail makes a short one-line detail string.
func boundedDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
