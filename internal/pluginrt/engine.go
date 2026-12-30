// Package pluginrt runs single-file JavaScript plugins inside a contained QuickJS/WASI runtime.
package pluginrt

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"falco/internal/httpegress"
	"falco/internal/redact"
)

const (
	// DefaultTimeout bounds one plugin operation call unless overridden within MaxTimeout.
	DefaultTimeout = 30 * time.Second
	// MaxTimeout is the hard wall-clock ceiling for one plugin call.
	MaxTimeout = 5 * time.Minute
	// DefaultMemoryPages caps linear WASM memory at 16 MiB (256 * 64 KiB pages).
	DefaultMemoryPages uint32 = 256
	// MaxMemoryPages is the hard linear WASM memory ceiling (64 MiB).
	MaxMemoryPages uint32 = 1024
	// DefaultJSMemoryBytes caps the QuickJS heap strictly below the WASM page ceiling.
	DefaultJSMemoryBytes uint32 = 10 << 20
	// DefaultJSStackBytes caps the QuickJS call stack to prevent deep recursion crashes.
	DefaultJSStackBytes uint32 = 512 << 10
	// DefaultMaxOutputBytes caps the final serialized JSON return value from a plugin.
	DefaultMaxOutputBytes uint32 = 2 << 20
	// DefaultMaxHelperCalls caps counted helper invocations per plugin call.
	DefaultMaxHelperCalls = 64
	// MaxHelperCallsCeiling is the hard cap for counted helper calls.
	MaxHelperCallsCeiling = 256
	// DefaultMaxStreamEvents caps ctx.emit events per call.
	DefaultMaxStreamEvents = 4096
	// DefaultMaxStreamEventBytes caps each ctx.emit event JSON payload.
	DefaultMaxStreamEventBytes = 64 << 10
	// DefaultMaxStreamTotalBytes caps cumulative ctx.emit bytes per call.
	DefaultMaxStreamTotalBytes = 4 << 20
	// DefaultMaxStreamHTTPBytes caps total bytes read from one http.stream response.
	DefaultMaxStreamHTTPBytes = 16 << 20
	// MaxStreamChunks caps http.stream_next reads for one open stream.
	MaxStreamChunks = 16384
)

var (
	// ErrInvalidCall reports malformed plugin inputs, limits or configuration.
	ErrInvalidCall = errors.New("pluginrt: invalid plugin call")
	// ErrPermissionDenied reports an attempt to use an undeclared helper, destination or secret.
	ErrPermissionDenied = errors.New("pluginrt: permission denied")
	// ErrTimeout reports cancellation or exceeded execution time.
	ErrTimeout = errors.New("pluginrt: execution timed out or cancelled")
	// ErrMemoryLimit reports exhausted QuickJS or WASM memory.
	ErrMemoryLimit = errors.New("pluginrt: memory limit exceeded")
	// ErrOutputLimit reports an oversized return payload or emitted event stream.
	ErrOutputLimit = errors.New("pluginrt: output limit exceeded")
	// ErrHelperLimit reports exceeding the per-call helper invocation limit.
	ErrHelperLimit = errors.New("pluginrt: helper call limit exceeded")
	// ErrPluginError reports an unhandled JavaScript exception or invalid return value.
	ErrPluginError = errors.New("pluginrt: plugin execution error")
	// ErrRequestID reports an unknown, expired, reused or mismatched request correlation ID.
	ErrRequestID = errors.New("pluginrt: invalid or inactive request ID")
)

// Engine executes one plugin operation inside an isolated runtime.
type Engine interface {
	Call(ctx context.Context, call Call) (Response, error)
	Close(ctx context.Context) error
}

// ApprovedDestination authorizes exact outbound HTTP(S) target host and port access.
type ApprovedDestination struct {
	Scheme            string
	Hostname          string
	Port              uint16
	AllowPrivate      bool
	AllowInsecureHTTP bool
}

// ApprovedSocket authorizes one named TLS-protected TCP endpoint. The plugin
// can only open the endpoint by name; the host, port and security mode are
// fixed by the core. Security is "tls" (encrypted from the first byte) or
// "starttls" (plain greeting, then the plugin asks to upgrade). Plain text
// beyond that point is never allowed.
type ApprovedSocket struct {
	Name         string
	Hostname     string
	Port         uint16
	Security     string
	AllowPrivate bool
}

// SocketDialer opens approved TCP connections. *httpegress.Client implements it.
type SocketDialer interface {
	DialTCP(ctx context.Context, hostname string, port uint16) (net.Conn, string, error)
}

// SecretBinding binds one secret setting to one destination and HTTP header name.
type SecretBinding struct {
	Setting  string
	Scheme   string
	Hostname string
	Port     uint16
	Header   string
}

// Permissions captures the core-enforced grants for one plugin call.
type Permissions struct {
	Helpers        []string
	Destinations   []ApprovedDestination
	SecretBindings []SecretBinding
	RawSecrets     []string
	// Sockets are the endpoints the tcp helper may open, by name.
	Sockets []ApprovedSocket
	// SocketSecrets name secret settings the tcp helper may write to its
	// sockets. The plugin never sees their values.
	SocketSecrets []string
}

// Limits configures per-invocation runtime resource ceilings.
type Limits struct {
	Timeout             time.Duration
	JSMemoryBytes       uint32
	JSStackBytes        uint32
	MaxOutputBytes      uint32
	MaxHelperCalls      int
	MaxStreamEvents     int
	MaxStreamEventBytes int
	MaxStreamTotalBytes int
	MaxStreamHTTPBytes  int
}

// Logger receives redacted log entries emitted by the plugin log helper.
type Logger interface {
	Log(level, message string, fields json.RawMessage)
}

// StateStore holds small, bounded, in-memory per-instance state across calls.
type StateStore interface {
	Get(key string) (json.RawMessage, bool, error)
	Set(key string, value json.RawMessage) error
	Delete(key string) (bool, error)
	Keys() ([]string, error)
}

// RecordStore is the plugin's own record collection, already bound to one
// plugin instance (and workspace) and its declared schema. The runtime only
// passes calls through; the store owns every rule.
type RecordStore interface {
	Put(ctx context.Context, collection, id string, fields map[string]any) error
	Get(ctx context.Context, collection, id string) (map[string]any, bool, error)
	Delete(ctx context.Context, collection, id string) (bool, error)
	List(ctx context.Context, collection, after string, limit int) ([]RecordEntry, error)
}

// FileOperationCapability is a one-call, host-owned action bound to an
// already-validated adapter request. The runtime exposes only an acknowledgement
// to JavaScript; the adapter retains and validates the returned bytes itself.
type FileOperationCapability interface {
	Execute(ctx context.Context) (json.RawMessage, error)
}

// RecordEntry is one record returned by a list call.
type RecordEntry struct {
	ID     string         `json:"id"`
	Fields map[string]any `json:"fields"`
}

// HTTPTransport executes validated outbound HTTP requests and streams.
type HTTPTransport interface {
	Do(ctx context.Context, req httpegress.Request) (*httpegress.Response, error)
	DoStream(ctx context.Context, req httpegress.Request) (*httpegress.StreamResponse, error)
}

// Call defines one isolated plugin invocation.
type Call struct {
	PluginID    string
	InstanceID  string
	Code        string
	Operation   string
	Request     any
	Permissions Permissions
	Secrets     map[string]string
	Limits      Limits
	State       StateStore
	// Records is nil when the plugin declares no records; the helper is then denied.
	Records RecordStore
	// AttachmentData contains only the adapter-approved bytes for this call.
	// Socket writes can transfer bounded slices without exposing bytes to JavaScript.
	AttachmentData map[string][]byte
	// FileOperation is a one-shot, call-scoped capability; nil denies file access.
	FileOperation FileOperationCapability
	Logger        Logger
	Redactor      *redact.Redactor
	OnEmit        func(json.RawMessage) error
	HTTPClient    HTTPTransport
	// Dialer overrides the socket dialer (tests only); nil builds the default.
	Dialer   SocketDialer
	Registry *RequestRegistry
}

// Response holds the correlated output and emitted stream events from one call.
type Response struct {
	RequestID string
	Output    json.RawMessage
	Events    []json.RawMessage
}

// normalizeLimits fills defaults and rejects out-of-bounds ceilings.
func normalizeLimits(l Limits, maxWASMBytes uint32) (Limits, error) {
	if l.Timeout == 0 {
		l.Timeout = DefaultTimeout
	}
	if l.Timeout < time.Millisecond || l.Timeout > MaxTimeout {
		return Limits{}, ErrInvalidCall
	}
	if l.JSMemoryBytes == 0 {
		l.JSMemoryBytes = DefaultJSMemoryBytes
	}
	if l.JSMemoryBytes < 256<<10 || l.JSMemoryBytes >= maxWASMBytes {
		return Limits{}, ErrInvalidCall
	}
	if l.JSStackBytes == 0 {
		l.JSStackBytes = DefaultJSStackBytes
	}
	if l.JSStackBytes < 16<<10 || l.JSStackBytes > 4<<20 {
		return Limits{}, ErrInvalidCall
	}
	if l.MaxOutputBytes == 0 {
		l.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if l.MaxOutputBytes > 16<<20 {
		return Limits{}, ErrInvalidCall
	}
	// The reactor's own output cap needs its slack above the host's limit
	// (see Call), so an engine too small for the requested output is refused
	// here instead of silently capping the reactor below the host's check.
	if uint64(l.MaxOutputBytes)+reactorOutputSlack > uint64(maxWASMBytes) {
		return Limits{}, ErrInvalidCall
	}
	if l.MaxHelperCalls == 0 {
		l.MaxHelperCalls = DefaultMaxHelperCalls
	}
	if l.MaxHelperCalls < 0 || l.MaxHelperCalls > MaxHelperCallsCeiling {
		return Limits{}, ErrInvalidCall
	}
	if l.MaxStreamEvents == 0 {
		l.MaxStreamEvents = DefaultMaxStreamEvents
	}
	if l.MaxStreamEvents < 0 || l.MaxStreamEvents > 65536 {
		return Limits{}, ErrInvalidCall
	}
	if l.MaxStreamEventBytes == 0 {
		l.MaxStreamEventBytes = DefaultMaxStreamEventBytes
	}
	if l.MaxStreamEventBytes < 64 || l.MaxStreamEventBytes > 1<<20 {
		return Limits{}, ErrInvalidCall
	}
	if l.MaxStreamTotalBytes == 0 {
		l.MaxStreamTotalBytes = DefaultMaxStreamTotalBytes
	}
	if l.MaxStreamTotalBytes < 64 || l.MaxStreamTotalBytes > 16<<20 {
		return Limits{}, ErrInvalidCall
	}
	if l.MaxStreamHTTPBytes == 0 {
		l.MaxStreamHTTPBytes = DefaultMaxStreamHTTPBytes
	}
	if l.MaxStreamHTTPBytes < 64 || l.MaxStreamHTTPBytes > 64<<20 {
		return Limits{}, ErrInvalidCall
	}
	return l, nil
}
