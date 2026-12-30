// This file enforces helper permissions, bounds, secret binding and state isolation.
package pluginrt

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"falco/internal/httpegress"
)

const (
	maxStateKeys       = 64
	maxStateKeyBytes   = 128
	maxStateValueBytes = 16 << 10
	maxStateTotalBytes = 64 << 10
	maxLogMessageBytes = 4096
	maxLogFieldsBytes  = 16 << 10
	maxCryptoInput     = 1 << 20
	maxRandomBytes     = 4096
	maxOpenStreams     = 4
	streamChunkSize    = 16 << 10
)

// MemoryStateStore keeps bounded in-memory state scoped to one plugin instance.
type MemoryStateStore struct {
	mu    sync.Mutex
	items map[string]json.RawMessage
	total int
}

// NewMemoryStateStore creates an empty bounded instance state store.
func NewMemoryStateStore() *MemoryStateStore {
	return &MemoryStateStore{items: make(map[string]json.RawMessage)}
}

// Get returns a copy of the stored JSON value for key.
func (s *MemoryStateStore) Get(key string) (json.RawMessage, bool, error) {
	if !validStateKey(key) {
		return nil, false, ErrInvalidCall
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	val, ok := s.items[key]
	if !ok {
		return nil, false, nil
	}
	return append(json.RawMessage(nil), val...), true, nil
}

// Set stores a bounded UTF-8 JSON value for key.
func (s *MemoryStateStore) Set(key string, value json.RawMessage) error {
	if !validStateKey(key) || len(value) == 0 || len(value) > maxStateValueBytes ||
		!utf8.Valid(value) || !json.Valid(value) {
		return ErrInvalidCall
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prevLen := len(s.items[key])
	if _, exists := s.items[key]; !exists && len(s.items) >= maxStateKeys {
		return ErrOutputLimit
	}
	nextTotal := s.total - prevLen + len(value)
	if !existsKey(s.items, key) {
		nextTotal += len(key)
	}
	if nextTotal > maxStateTotalBytes {
		return ErrOutputLimit
	}
	s.items[key] = append(json.RawMessage(nil), value...)
	s.total = nextTotal
	return nil
}

// Delete removes key from the instance state store.
func (s *MemoryStateStore) Delete(key string) (bool, error) {
	if !validStateKey(key) {
		return false, ErrInvalidCall
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.items[key]
	if !ok {
		return false, nil
	}
	s.total -= len(key) + len(prev)
	delete(s.items, key)
	return true, nil
}

// Keys returns all stored keys in sorted order.
func (s *MemoryStateStore) Keys() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.items))
	for k := range s.items {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys, nil
}

func existsKey(m map[string]json.RawMessage, key string) bool {
	_, ok := m[key]
	return ok
}

func validStateKey(key string) bool {
	return key != "" && len(key) <= maxStateKeyBytes && utf8.ValidString(key) && !strings.ContainsRune(key, 0)
}

type openStream struct {
	body io.ReadCloser
	// b64 makes chunks arrive as base64 text instead of raw UTF-8, so binary
	// bodies (audio files) survive the JSON boundary uncorrupted. In that mode
	// carry holds back 1-2 bytes so every chunk except the last encodes a whole
	// number of 3-byte groups: the base64 pieces concatenate into one valid
	// string. In text mode carry holds the incomplete UTF-8 tail of the
	// previous read so a multi-byte character is never split across chunks.
	b64       bool
	carry     []byte
	bytes     int
	chunks    int
	truncated bool
}

// callDispatcher handles permission-checked helper invocations for a single plugin call.
type callDispatcher struct {
	ctx        context.Context
	call       Call
	limits     Limits
	allowed    map[string]bool
	httpClient HTTPTransport

	mu                sync.Mutex
	helperCalls       int
	fileOperationUsed bool
	events            []json.RawMessage
	eventsBytes       int
	streams           map[string]*openStream
	nextStreamID      int
	sockets           map[string]*socketConn
	nextSocketID      int
	socketOps         int
	socketBytes       int
	socketWritten     int
	dialer            SocketDialer
	fatalErr          error
	// catchables holds the exact messages the host handed to the guest as
	// catchable errors during this call. A returned error kind may only come
	// from one of these: the guest forges any text it likes, so a message
	// matching nothing the host issued is a plain plugin error.
	catchables []string
}

func newCallDispatcher(ctx context.Context, call Call, limits Limits) (*callDispatcher, error) {
	allowed := make(map[string]bool, len(call.Permissions.Helpers))
	for _, h := range call.Permissions.Helpers {
		switch h {
		case "http", "log", "crypto", "time", "tcp":
			allowed[h] = true
		default:
			return nil, ErrInvalidCall
		}
	}
	client := call.HTTPClient
	if client == nil && allowed["http"] {
		var err error
		client, err = buildHTTPClient(call.Permissions.Destinations, limits.MaxStreamHTTPBytes, limits.Timeout)
		if err != nil {
			return nil, err
		}
	}
	state := call.State
	if state == nil {
		state = NewMemoryStateStore()
	}
	call.State = state
	return &callDispatcher{
		ctx:        ctx,
		call:       call,
		limits:     limits,
		allowed:    allowed,
		httpClient: client,
		streams:    make(map[string]*openStream),
		sockets:    make(map[string]*socketConn),
		dialer:     call.Dialer,
	}, nil
}

// buildHTTPClient builds the egress client; plain requests may take as long as the call timeout allows.
func buildHTTPClient(destinations []ApprovedDestination, maxStreamBytes int, timeout time.Duration) (*httpegress.Client, error) {
	if len(destinations) == 0 {
		return httpegress.New(nil)
	}
	dests := make([]httpegress.Destination, 0, len(destinations))
	opts := httpegress.Options{MaxStreamBytes: maxStreamBytes, RequestTimeout: timeout}
	for _, d := range destinations {
		// Each destination keeps its own private/insecure permission: the
		// client vets every request against the matched destination's flags,
		// so one permissive destination never widens another's.
		dests = append(dests, httpegress.Destination{
			Hostname: d.Hostname, Port: d.Port,
			AllowPrivate: d.AllowPrivate, AllowInsecureHTTP: d.AllowInsecureHTTP,
		})
	}
	client, err := httpegress.NewWithOptions(dests, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPermissionDenied, err)
	}
	return client, nil
}

func (d *callDispatcher) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, s := range d.streams {
		_ = s.body.Close()
		delete(d.streams, id)
	}
	for id, s := range d.sockets {
		_ = s.conn.Close()
		delete(d.sockets, id)
	}
}

func (d *callDispatcher) consumeHelperCall() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.helperCalls >= d.limits.MaxHelperCalls {
		return ErrHelperLimit
	}
	d.helperCalls++
	return nil
}

// setFatal records an uncatchable limit or cancellation error for this call.
func (d *callDispatcher) setFatal(err error) {
	if err == nil {
		return
	}
	d.mu.Lock()
	if d.fatalErr == nil {
		d.fatalErr = err
	}
	d.mu.Unlock()
}

// fatal returns any recorded uncatchable error or context failure.
func (d *callDispatcher) fatal() error {
	d.mu.Lock()
	err := d.fatalErr
	d.mu.Unlock()
	if err != nil {
		return err
	}
	return d.ctx.Err()
}

// recordCatchable remembers one message the host handed to the guest as a
// catchable error, so the call's returned error kind can be tied to something
// the host actually enforced. The slice stays small: helper calls are capped.
func (d *callDispatcher) recordCatchable(msg string) {
	if msg == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.catchables) < 64 {
		d.catchables = append(d.catchables, msg)
	}
}

// catchableKind returns the error kind of a host-issued catchable message
// contained in the guest's error text, or nil when the text matches nothing
// the host issued during this call. Matching runs over the recorded messages
// only, so a plugin cannot forge a kind by throwing sentinel text itself.
func (d *callDispatcher) catchableKind(guestMsg string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.catchables {
		if !strings.Contains(guestMsg, m) {
			continue
		}
		switch {
		case strings.Contains(m, ErrPermissionDenied.Error()):
			return ErrPermissionDenied
		case strings.Contains(m, ErrOutputLimit.Error()):
			return ErrOutputLimit
		case strings.Contains(m, ErrHelperLimit.Error()):
			return ErrHelperLimit
		case strings.Contains(m, ErrMemoryLimit.Error()):
			return ErrMemoryLimit
		default:
			return ErrPluginError
		}
	}
	return nil
}

// dispatch routes one helper call from the guest after checking permissions and bounds.
func (d *callDispatcher) dispatch(op string, payload []byte) (out []byte, catchableErr string, fatalErr error) {
	if err := d.ctx.Err(); err != nil {
		d.setFatal(ErrTimeout)
		return nil, "", ErrTimeout
	}
	switch op {
	case "ctx.cancelled":
		resp, _ := json.Marshal(struct {
			Cancelled bool `json:"cancelled"`
		}{Cancelled: d.ctx.Err() != nil})
		return resp, "", nil
	case "ctx.emit":
		if err := d.handleEmit(payload); err != nil {
			if errors.Is(err, ErrOutputLimit) || errors.Is(err, ErrTimeout) {
				d.setFatal(err)
				return nil, "", err
			}
			return nil, err.Error(), nil
		}
		return []byte(`{"ok":true}`), "", nil
	case "ctx.files.execute":
		if len(payload) != 0 || d.call.FileOperation == nil {
			return nil, ErrPermissionDenied.Error(), nil
		}
		d.mu.Lock()
		if d.fileOperationUsed {
			d.mu.Unlock()
			d.setFatal(ErrPermissionDenied)
			return nil, "", ErrPermissionDenied
		}
		d.fileOperationUsed = true
		d.mu.Unlock()
		if err := d.consumeHelperCall(); err != nil {
			d.setFatal(err)
			return nil, "", err
		}
		if _, err := d.call.FileOperation.Execute(d.ctx); err != nil {
			d.setFatal(err)
			return nil, "", err
		}
		return []byte(`{"ok":true}`), "", nil
	case "http.stream_next":
		res, msg, fatal := d.handleStreamNext(payload)
		if fatal != nil {
			d.setFatal(fatal)
		}
		return res, msg, fatal
	case "http.stream_close":
		return d.handleStreamClose(payload)
	}

	// ctx.emit, http.stream_next, http.stream_close and tcp.* are handled
	// before the shared helper-call counter because each carries its own
	// bound that the shared counter would either duplicate or break:
	// ctx.emit is limited by MaxStreamEvents and MaxStreamTotalBytes,
	// stream_next by MaxStreamChunks and MaxStreamHTTPBytes per stream (and
	// stream_open, which does consume a helper call, bounds how many streams
	// exist), stream_close only removes a stream, and tcp.* by maxSocketOps
	// plus the cumulative read and write ceilings — a mail session needs far
	// more socket operations than the shared helper budget allows.
	if strings.HasPrefix(op, "tcp.") {
		res, msg, fatal := d.handleSocket(op, payload)
		if fatal != nil {
			d.setFatal(fatal)
		}
		return res, msg, fatal
	}

	if err := d.consumeHelperCall(); err != nil {
		d.setFatal(err)
		return nil, "", err
	}

	switch op {
	case "http.request":
		if !d.allowed["http"] {
			return nil, ErrPermissionDenied.Error(), nil
		}
		res, err := d.handleHTTPRequest(payload)
		if err != nil {
			return nil, err.Error(), nil
		}
		return res, "", nil
	case "http.stream_open":
		if !d.allowed["http"] {
			return nil, ErrPermissionDenied.Error(), nil
		}
		res, err := d.handleStreamOpen(payload)
		if err != nil {
			return nil, err.Error(), nil
		}
		return res, "", nil
	case "log":
		if !d.allowed["log"] {
			return nil, ErrPermissionDenied.Error(), nil
		}
		if err := d.handleLog(payload); err != nil {
			return nil, err.Error(), nil
		}
		return []byte(`{"ok":true}`), "", nil
	case "crypto.sha256", "crypto.hmacSha256", "crypto.randomBytes":
		if !d.allowed["crypto"] {
			return nil, ErrPermissionDenied.Error(), nil
		}
		res, err := handleCrypto(op, payload)
		if err != nil {
			return nil, err.Error(), nil
		}
		return res, "", nil
	case "time.now":
		if !d.allowed["time"] {
			return nil, ErrPermissionDenied.Error(), nil
		}
		res, _ := json.Marshal(struct {
			UnixMs int64 `json:"unix_ms"`
		}{UnixMs: time.Now().UTC().UnixMilli()})
		return res, "", nil
	case "ctx.state.get", "ctx.state.set", "ctx.state.delete", "ctx.state.keys":
		res, err := d.handleState(op, payload)
		if err != nil {
			return nil, err.Error(), nil
		}
		return res, "", nil
	case "ctx.records.put", "ctx.records.get", "ctx.records.delete", "ctx.records.list":
		if d.call.Records == nil {
			return nil, ErrPermissionDenied.Error(), nil
		}
		res, err := d.handleRecords(op, payload)
		if err != nil {
			return nil, err.Error(), nil
		}
		return res, "", nil
	default:
		return nil, ErrPermissionDenied.Error(), nil
	}
}

func (d *callDispatcher) handleEmit(payload []byte) error {
	if len(payload) == 0 || len(payload) > d.limits.MaxStreamEventBytes || !utf8.Valid(payload) || !json.Valid(payload) {
		return ErrOutputLimit
	}
	copied := append(json.RawMessage(nil), payload...)
	d.mu.Lock()
	if len(d.events) >= d.limits.MaxStreamEvents || d.eventsBytes+len(copied) > d.limits.MaxStreamTotalBytes {
		d.mu.Unlock()
		return ErrOutputLimit
	}
	d.events = append(d.events, copied)
	d.eventsBytes += len(copied)
	d.mu.Unlock()

	if d.call.OnEmit != nil {
		return d.call.OnEmit(copied)
	}
	return nil
}

type jsHTTPRequest struct {
	Method  string                     `json:"method"`
	URL     string                     `json:"url"`
	Headers map[string]json.RawMessage `json:"headers"`
	Body    string                     `json:"body"`
	// B64 asks for the response as base64 text (http.stream only): chunks then
	// arrive in `data` as concatenatable base64 of the raw bytes, so binary
	// bodies such as audio files are not corrupted by UTF-8 decoding.
	B64 bool `json:"b64,omitempty"`
}

type secretHeaderRef struct {
	Secret string `json:"secret"`
	Prefix string `json:"prefix"`
	Suffix string `json:"suffix"`
	// BasicUser, when set, makes the header an HTTP Basic credential:
	// "Basic " + base64(BasicUser + ":" + secret). It cannot be combined with
	// Prefix or Suffix. The secret stays inside the core; the plugin only
	// supplies the (non-secret) user name.
	BasicUser string `json:"basic_user"`
}

// parseHTTPRequest checks one plugin HTTP request against the approved
// destinations and returns it plus the base64-response flag (http.stream only).
func (d *callDispatcher) parseHTTPRequest(payload []byte) (httpegress.Request, bool, error) {
	if len(payload) == 0 || len(payload) > httpegress.MaxBodyBytes+httpegress.MaxHeaderBytes+httpegress.MaxURLBytes {
		return httpegress.Request{}, false, ErrInvalidCall
	}
	var raw jsHTTPRequest
	if err := json.Unmarshal(payload, &raw); err != nil {
		return httpegress.Request{}, false, ErrInvalidCall
	}
	if raw.Method == "" {
		raw.Method = http.MethodGet
	}
	u, err := url.Parse(raw.URL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return httpegress.Request{}, false, ErrPermissionDenied
	}
	dest, ok := d.matchApprovedDestination(u)
	if !ok {
		return httpegress.Request{}, false, ErrPermissionDenied
	}

	headers := make(http.Header)
	for name, valRaw := range raw.Headers {
		if name == "" || strings.ContainsAny(name, "\r\n\x00") {
			return httpegress.Request{}, false, ErrInvalidCall
		}
		var strVal string
		if err := json.Unmarshal(valRaw, &strVal); err == nil {
			headers.Add(name, strVal)
			continue
		}
		var ref secretHeaderRef
		if err := json.Unmarshal(valRaw, &ref); err != nil || ref.Secret == "" {
			return httpegress.Request{}, false, ErrInvalidCall
		}
		injected, err := d.resolveSecretHeader(dest, name, ref)
		if err != nil {
			return httpegress.Request{}, false, err
		}
		headers.Add(name, injected)
	}

	return httpegress.Request{
		Method:  strings.ToUpper(raw.Method),
		URL:     raw.URL,
		Headers: headers,
		Body:    []byte(raw.Body),
	}, raw.B64, nil
}

func (d *callDispatcher) matchApprovedDestination(u *url.URL) (ApprovedDestination, bool) {
	scheme := strings.ToLower(u.Scheme)
	var port uint64
	switch scheme {
	case "https":
		port = 443
	case "http":
		port = 80
	default:
		return ApprovedDestination{}, false
	}
	if u.Port() != "" {
		parsed, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || parsed == 0 {
			return ApprovedDestination{}, false
		}
		port = parsed
	}
	host := strings.ToLower(u.Hostname())
	for _, dest := range d.call.Permissions.Destinations {
		if dest.Scheme != "" && !strings.EqualFold(dest.Scheme, scheme) {
			continue
		}
		if scheme == "http" && !dest.AllowInsecureHTTP {
			continue
		}
		if strings.EqualFold(dest.Hostname, host) && dest.Port == uint16(port) {
			return dest, true
		}
	}
	return ApprovedDestination{}, false
}

// resolveSecretHeader builds the value of a header that carries a secret. It
// checks the plugin declared a binding for this setting, host, port and header,
// rejects values that could inject extra headers, and returns either
// prefix+secret+suffix or an HTTP Basic credential when BasicUser is set.
func (d *callDispatcher) resolveSecretHeader(dest ApprovedDestination, headerName string, ref secretHeaderRef) (string, error) {
	if strings.ContainsAny(ref.Prefix, "\r\n\x00") || strings.ContainsAny(ref.Suffix, "\r\n\x00") {
		return "", ErrInvalidCall
	}
	bound := false
	for _, b := range d.call.Permissions.SecretBindings {
		if b.Setting != ref.Secret {
			continue
		}
		if b.Scheme != "" && !strings.EqualFold(b.Scheme, dest.Scheme) {
			continue
		}
		if strings.EqualFold(b.Hostname, dest.Hostname) && b.Port == dest.Port &&
			strings.EqualFold(b.Header, headerName) {
			bound = true
			break
		}
	}
	if !bound {
		return "", ErrPermissionDenied
	}
	secretVal, ok := d.call.Secrets[ref.Secret]
	if !ok || secretVal == "" || strings.ContainsAny(secretVal, "\r\n\x00") {
		return "", ErrPermissionDenied
	}
	if ref.BasicUser != "" {
		if ref.Prefix != "" || ref.Suffix != "" || strings.ContainsAny(ref.BasicUser, ":\r\n\x00") {
			return "", ErrInvalidCall
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(ref.BasicUser+":"+secretVal)), nil
	}
	return ref.Prefix + secretVal + ref.Suffix, nil
}

func (d *callDispatcher) handleHTTPRequest(payload []byte) ([]byte, error) {
	if d.httpClient == nil {
		return nil, ErrPermissionDenied
	}
	req, _, err := d.parseHTTPRequest(payload)
	if err != nil {
		return nil, err
	}
	resp, err := d.httpClient.Do(d.ctx, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}{
		Status:  resp.StatusCode,
		Headers: flattenHeaders(resp.Headers),
		Body:    string(resp.Body),
	})
}

func (d *callDispatcher) handleStreamOpen(payload []byte) ([]byte, error) {
	if d.httpClient == nil {
		return nil, ErrPermissionDenied
	}
	d.mu.Lock()
	openCount := len(d.streams)
	d.mu.Unlock()
	if openCount >= maxOpenStreams {
		return nil, ErrHelperLimit
	}
	req, b64, err := d.parseHTTPRequest(payload)
	if err != nil {
		return nil, err
	}
	sr, err := d.httpClient.DoStream(d.ctx, req)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	if len(d.streams) >= maxOpenStreams {
		d.mu.Unlock()
		_ = sr.Body.Close()
		return nil, ErrHelperLimit
	}
	d.nextStreamID++
	id := "stream-" + strconv.Itoa(d.nextStreamID)
	d.streams[id] = &openStream{body: sr.Body, b64: b64}
	d.mu.Unlock()

	return json.Marshal(struct {
		StreamID string            `json:"stream_id"`
		Status   int               `json:"status"`
		Headers  map[string]string `json:"headers"`
	}{
		StreamID: id,
		Status:   sr.StatusCode,
		Headers:  flattenHeaders(sr.Headers),
	})
}

func (d *callDispatcher) handleStreamNext(payload []byte) ([]byte, string, error) {
	var arg struct {
		StreamID string `json:"stream_id"`
	}
	if err := json.Unmarshal(payload, &arg); err != nil || arg.StreamID == "" {
		return nil, ErrInvalidCall.Error(), nil
	}
	d.mu.Lock()
	stream, ok := d.streams[arg.StreamID]
	d.mu.Unlock()
	if !ok {
		return nil, ErrInvalidCall.Error(), nil
	}
	if stream.chunks >= MaxStreamChunks {
		return nil, "", ErrOutputLimit
	}

	buf := make([]byte, streamChunkSize)
	n, err := stream.body.Read(buf)
	if n > 0 {
		stream.chunks++
		stream.bytes += n
		if stream.bytes > d.limits.MaxStreamHTTPBytes {
			return nil, "", ErrOutputLimit
		}
		data := append(stream.carry, buf[:n]...)
		var out string
		if stream.b64 {
			// Encode whole 3-byte groups only; the rest waits in carry so every
			// chunk but the last is padding-free and the pieces concatenate
			// into one valid base64 string.
			cut := len(data) / 3 * 3
			out = base64.StdEncoding.EncodeToString(data[:cut])
			stream.carry = append([]byte(nil), data[cut:]...)
		} else {
			cut := completeUTF8Prefix(data)
			out = string(data[:cut])
			stream.carry = append([]byte(nil), data[cut:]...)
		}
		res, marshalErr := json.Marshal(struct {
			Done bool   `json:"done"`
			Data string `json:"data"`
		}{Done: false, Data: out})
		return res, "", marshalErr
	}
	if errors.Is(err, io.EOF) && len(stream.carry) > 0 {
		// Flush the dangling tail: a partial UTF-8 character (invalid UTF-8
		// becomes U+FFFD) in text mode, the final padded base64 group in b64 mode.
		tail := stream.carry
		stream.carry = nil
		out := string(tail)
		if stream.b64 {
			out = base64.StdEncoding.EncodeToString(tail)
		}
		res, marshalErr := json.Marshal(struct {
			Done bool   `json:"done"`
			Data string `json:"data"`
		}{Done: false, Data: out})
		return res, "", marshalErr
	}
	if errors.Is(err, io.EOF) {
		res, marshalErr := json.Marshal(struct {
			Done      bool `json:"done"`
			Bytes     int  `json:"bytes"`
			Truncated bool `json:"truncated"`
		}{Done: true, Bytes: stream.bytes, Truncated: stream.truncated})
		return res, "", marshalErr
	}
	if errors.Is(err, httpegress.ErrTooLarge) {
		return nil, "", ErrOutputLimit
	}
	if d.ctx.Err() != nil {
		return nil, "", ErrTimeout
	}
	return nil, err.Error(), nil
}

// completeUTF8Prefix returns the length of data without a trailing incomplete
// UTF-8 sequence (at most three bytes), so chunks end on character boundaries.
func completeUTF8Prefix(data []byte) int {
	for back := 1; back <= utf8.UTFMax-1 && back <= len(data); back++ {
		i := len(data) - back
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				return i
			}
			break
		}
	}
	return len(data)
}

func (d *callDispatcher) handleStreamClose(payload []byte) ([]byte, string, error) {
	var arg struct {
		StreamID string `json:"stream_id"`
	}
	if err := json.Unmarshal(payload, &arg); err != nil || arg.StreamID == "" {
		return []byte(`{"ok":true}`), "", nil
	}
	d.mu.Lock()
	stream, ok := d.streams[arg.StreamID]
	if ok {
		delete(d.streams, arg.StreamID)
	}
	d.mu.Unlock()
	if ok {
		_ = stream.body.Close()
	}
	return []byte(`{"ok":true}`), "", nil
}

func flattenHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return out
}

func (d *callDispatcher) handleLog(payload []byte) error {
	var entry struct {
		Level   string          `json:"level"`
		Message string          `json:"message"`
		Fields  json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(payload, &entry); err != nil {
		return ErrInvalidCall
	}
	switch entry.Level {
	case "info", "warn", "error":
	default:
		return ErrInvalidCall
	}
	if len(entry.Message) > maxLogMessageBytes || len(entry.Fields) > maxLogFieldsBytes || !utf8.ValidString(entry.Message) {
		return ErrOutputLimit
	}
	msg := entry.Message
	var fields json.RawMessage
	if len(entry.Fields) > 0 && string(entry.Fields) != "null" {
		if !utf8.Valid(entry.Fields) || !json.Valid(entry.Fields) {
			return ErrInvalidCall
		}
		fields = entry.Fields
	}
	// A logger without a redactor must never receive raw plugin text, which
	// may carry secrets: fail closed with a marker instead of logging it.
	// RuntimeConfig always pairs the two, so this guards future callers.
	if d.call.Logger != nil && d.call.Redactor == nil {
		msg = "[REDACTION_FAILED]"
		fields = nil
	} else if d.call.Redactor != nil {
		var err error
		msg, err = d.call.Redactor.Redact(msg)
		if err != nil {
			msg = "[REDACTION_FAILED]"
			fields = nil
		} else if len(fields) > 0 {
			redactedFields, err := d.call.Redactor.Redact(string(fields))
			if err != nil || !json.Valid([]byte(redactedFields)) {
				fields = json.RawMessage(`{"redaction_failed":true}`)
			} else {
				fields = json.RawMessage(redactedFields)
			}
		}
	}
	if d.call.Logger != nil {
		d.call.Logger.Log(entry.Level, msg, fields)
	}
	return nil
}

func handleCrypto(op string, payload []byte) ([]byte, error) {
	switch op {
	case "crypto.sha256":
		var arg struct {
			B64 string `json:"b64"`
		}
		if err := json.Unmarshal(payload, &arg); err != nil {
			return nil, ErrInvalidCall
		}
		data, err := decodeBoundedB64(arg.B64, maxCryptoInput)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		return json.Marshal(struct {
			B64 string `json:"b64"`
		}{B64: base64.StdEncoding.EncodeToString(sum[:])})
	case "crypto.hmacSha256":
		var arg struct {
			KeyB64  string `json:"key_b64"`
			DataB64 string `json:"data_b64"`
		}
		if err := json.Unmarshal(payload, &arg); err != nil {
			return nil, ErrInvalidCall
		}
		key, err := decodeBoundedB64(arg.KeyB64, maxCryptoInput)
		if err != nil {
			return nil, err
		}
		data, err := decodeBoundedB64(arg.DataB64, maxCryptoInput)
		if err != nil {
			return nil, err
		}
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write(data)
		return json.Marshal(struct {
			B64 string `json:"b64"`
		}{B64: base64.StdEncoding.EncodeToString(mac.Sum(nil))})
	case "crypto.randomBytes":
		var arg struct {
			Length int `json:"length"`
		}
		if err := json.Unmarshal(payload, &arg); err != nil || arg.Length < 1 || arg.Length > maxRandomBytes {
			return nil, ErrInvalidCall
		}
		buf := make([]byte, arg.Length)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("crypto random bytes: %w", err)
		}
		return json.Marshal(struct {
			B64 string `json:"b64"`
		}{B64: base64.StdEncoding.EncodeToString(buf)})
	default:
		return nil, ErrPermissionDenied
	}
}

func decodeBoundedB64(s string, maxBytes int) ([]byte, error) {
	if base64.StdEncoding.DecodedLen(len(s)) > maxBytes+3 {
		return nil, ErrOutputLimit
	}
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(data) > maxBytes {
		return nil, ErrInvalidCall
	}
	return data, nil
}

func (d *callDispatcher) handleState(op string, payload []byte) ([]byte, error) {
	switch op {
	case "ctx.state.get":
		var arg struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(payload, &arg); err != nil {
			return nil, ErrInvalidCall
		}
		val, ok, err := d.call.State.Get(arg.Key)
		if err != nil {
			return nil, err
		}
		if !ok {
			return []byte(`{"value":null}`), nil
		}
		return json.Marshal(struct {
			Value json.RawMessage `json:"value"`
		}{Value: val})
	case "ctx.state.set":
		var arg struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(payload, &arg); err != nil {
			return nil, ErrInvalidCall
		}
		if err := d.call.State.Set(arg.Key, arg.Value); err != nil {
			return nil, err
		}
		return []byte(`{"ok":true}`), nil
	case "ctx.state.delete":
		var arg struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(payload, &arg); err != nil {
			return nil, ErrInvalidCall
		}
		deleted, err := d.call.State.Delete(arg.Key)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Deleted bool `json:"deleted"`
		}{Deleted: deleted})
	case "ctx.state.keys":
		keys, err := d.call.State.Keys()
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Keys []string `json:"keys"`
		}{Keys: keys})
	default:
		return nil, ErrPermissionDenied
	}
}
