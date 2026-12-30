// This file embeds the restricted QuickJS WASI reactor and enforces containment under wazero.
package pluginrt

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"falco/internal/pluginmeta"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

//go:embed qjs/reactor.wasm
var reactorWASM []byte

type dispatcherContextKey struct{}

// maxGuestErrorBytes caps how much of a plugin-supplied error message is
// copied into the Go error. The full message can be as large as
// MaxOutputBytes, and consumers embed these errors in logs and results, so
// only a small piece is kept (compare check.go and writeHostError).
const maxGuestErrorBytes = 512

// reactorOutputSlack is how far the reactor's own output cap sits above the
// MaxOutputBytes the host enforces, so oversized results reach the host's
// length check instead of being reported by the reactor as a forgeable text.
const reactorOutputSlack = 1 << 20

// WazeroConfig configures the shared compiled QuickJS/WASI runtime.
type WazeroConfig struct {
	// MemoryPages sets the hard linear WASM memory cap per module instance (64 KiB/page).
	MemoryPages uint32
}

// WazeroEngine runs plugins inside fresh, capability-free QuickJS WASM instances.
type WazeroEngine struct {
	runtime      wazero.Runtime
	compiled     wazero.CompiledModule
	memoryPages  uint32
	maxWASMBytes uint32
	nextInstance atomic.Uint64
}

// NewWazeroEngine compiles the embedded reactor once and installs locked-down host modules.
func NewWazeroEngine(ctx context.Context, cfg WazeroConfig) (*WazeroEngine, error) {
	if cfg.MemoryPages == 0 {
		cfg.MemoryPages = DefaultMemoryPages
	}
	if cfg.MemoryPages < 32 || cfg.MemoryPages > MaxMemoryPages {
		return nil, ErrInvalidCall
	}

	rcfg := wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(cfg.MemoryPages)
	rt := wazero.NewRuntimeWithConfig(ctx, rcfg)

	if err := installLockedWASI(ctx, rt); err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("install locked wasi: %w", err)
	}
	if err := installFalcoHost(ctx, rt); err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("install falco host: %w", err)
	}
	compiled, err := rt.CompileModule(ctx, reactorWASM)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("compile quickjs reactor: %w", err)
	}
	return &WazeroEngine{
		runtime:      rt,
		compiled:     compiled,
		memoryPages:  cfg.MemoryPages,
		maxWASMBytes: cfg.MemoryPages * 65536,
	}, nil
}

// Close releases the compiled module and wazero runtime.
func (e *WazeroEngine) Close(ctx context.Context) error {
	if e == nil || e.runtime == nil {
		return nil
	}
	return e.runtime.Close(ctx)
}

// Call executes one plugin operation inside a fresh isolated WASM instance.
func (e *WazeroEngine) Call(ctx context.Context, call Call) (Response, error) {
	if e == nil || e.runtime == nil || e.compiled == nil || ctx == nil {
		return Response{}, ErrInvalidCall
	}
	if call.PluginID == "" || call.Operation == "" || len(call.Code) == 0 ||
		len(call.Code) > pluginmeta.MaxPluginBytes || !utf8.ValidString(call.Code) ||
		!utf8.ValidString(call.Operation) || strings.ContainsRune(call.Operation, 0) {
		return Response{}, ErrInvalidCall
	}

	limits, err := normalizeLimits(call.Limits, e.maxWASMBytes)
	if err != nil {
		return Response{}, err
	}
	reqBytes := []byte("{}")
	if call.Request != nil {
		reqBytes, err = json.Marshal(call.Request)
		if err != nil || !utf8.Valid(reqBytes) {
			return Response{}, ErrInvalidCall
		}
	}
	if len(reqBytes) > pluginmeta.MaxPluginBytes {
		return Response{}, ErrInvalidCall
	}

	registry := call.Registry
	if registry == nil {
		registry = NewRequestRegistry()
	}
	requestID, err := registry.Register(call.PluginID, call.InstanceID, call.Operation, limits.Timeout)
	if err != nil {
		return Response{}, err
	}

	callCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()

	dispatcher, err := newCallDispatcher(callCtx, call, limits)
	if err != nil {
		registry.Cancel(requestID)
		return Response{}, err
	}
	defer dispatcher.close()

	execCtx := context.WithValue(callCtx, dispatcherContextKey{}, dispatcher)
	modName := fmt.Sprintf("plugin-%d", e.nextInstance.Add(1))
	mod, err := e.runtime.InstantiateModule(execCtx, e.compiled, wazero.NewModuleConfig().WithName(modName))
	if err != nil {
		registry.Cancel(requestID)
		if callCtx.Err() != nil {
			return Response{}, ErrTimeout
		}
		return Response{}, fmt.Errorf("instantiate plugin module: %w", err)
	}
	defer mod.Close(context.Background())

	codePtr, err := writeGuestBytes(execCtx, mod, []byte(call.Code))
	if err != nil {
		registry.Cancel(requestID)
		return Response{}, mapGuestErr(callCtx, err)
	}
	defer freeGuestPtr(mod, codePtr)

	opPtr, err := writeGuestBytes(execCtx, mod, []byte(call.Operation))
	if err != nil {
		registry.Cancel(requestID)
		return Response{}, mapGuestErr(callCtx, err)
	}
	defer freeGuestPtr(mod, opPtr)

	reqPtr, err := writeGuestBytes(execCtx, mod, reqBytes)
	if err != nil {
		registry.Cancel(requestID)
		return Response{}, mapGuestErr(callCtx, err)
	}
	defer freeGuestPtr(mod, reqPtr)

	outMetaPtr, err := allocGuest(execCtx, mod, 8)
	if err != nil {
		registry.Cancel(requestID)
		return Response{}, mapGuestErr(callCtx, err)
	}
	defer freeGuestPtr(mod, outMetaPtr)

	deadlineMs := float64(time.Now().Add(limits.Timeout).UTC().UnixMilli())
	// The reactor's own output cap sits one slack above the limit the host
	// enforces, so an oversized result or error message reaches the host's
	// length check below (outLen > MaxOutputBytes) and is refused there,
	// host-side, instead of arriving as an error text — a channel the guest
	// can forge byte-for-byte. The WASM memory cap stays the backstop for
	// anything larger than the slack.
	reactorCap := limits.MaxOutputBytes + reactorOutputSlack
	if reactorCap > e.maxWASMBytes || reactorCap < limits.MaxOutputBytes {
		reactorCap = e.maxWASMBytes
	}
	results, err := mod.ExportedFunction("falco_run").Call(
		execCtx,
		uint64(codePtr), uint64(len(call.Code)),
		uint64(opPtr), uint64(len(call.Operation)),
		uint64(reqPtr), uint64(len(reqBytes)),
		api.EncodeF64(deadlineMs),
		uint64(limits.JSMemoryBytes), uint64(limits.JSStackBytes), uint64(reactorCap),
		boolUint64(call.FileOperation != nil),
		uint64(outMetaPtr), uint64(outMetaPtr+4),
	)
	if err != nil {
		registry.Cancel(requestID)
		if fatal := dispatcher.fatal(); fatal != nil {
			if errors.Is(fatal, context.Canceled) || errors.Is(fatal, context.DeadlineExceeded) {
				return Response{}, ErrTimeout
			}
			return Response{}, fatal
		}
		return Response{}, fmt.Errorf("%w: %v", ErrMemoryLimit, err)
	}
	if fatal := dispatcher.fatal(); fatal != nil {
		registry.Cancel(requestID)
		if errors.Is(fatal, context.Canceled) || errors.Is(fatal, context.DeadlineExceeded) {
			return Response{}, ErrTimeout
		}
		return Response{}, fatal
	}

	rc := int32(results[0])
	outPtr, ok1 := mod.Memory().ReadUint32Le(outMetaPtr)
	outLen, ok2 := mod.Memory().ReadUint32Le(outMetaPtr + 4)
	var outBytes []byte
	if ok1 && ok2 && outPtr != 0 {
		defer freeGuestPtr(mod, outPtr)
		if outLen > 0 {
			if outLen > limits.MaxOutputBytes {
				registry.Cancel(requestID)
				return Response{}, ErrOutputLimit
			}
			raw, ok := mod.Memory().Read(outPtr, outLen)
			if !ok {
				registry.Cancel(requestID)
				return Response{}, ErrMemoryLimit
			}
			outBytes = append([]byte(nil), raw...)
		}
	}

	if rc < 0 {
		registry.Cancel(requestID)
		if callCtx.Err() != nil {
			return Response{}, ErrTimeout
		}
		return Response{}, ErrMemoryLimit
	}
	if rc > 0 {
		registry.Cancel(requestID)
		msg := strings.TrimSpace(string(outBytes))
		// Keep only a bounded piece of the plugin's text in the Go error
		// itself. The kind comes only from an error the host handed to the
		// guest during this call: the guest forges any text it likes,
		// including the sentinel messages and the engine's own limit texts,
		// so an unmatched message is a plain plugin error.
		short := truncateGuestMessage(msg, maxGuestErrorBytes)
		if kind := dispatcher.catchableKind(msg); kind != nil {
			return Response{}, fmt.Errorf("%w: %s", kind, short)
		}
		if short == "" {
			short = "plugin execution failed"
		}
		return Response{}, fmt.Errorf("%w: %s", ErrPluginError, short)
	}

	if len(outBytes) == 0 || !utf8.Valid(outBytes) || !json.Valid(outBytes) {
		registry.Cancel(requestID)
		return Response{}, ErrPluginError
	}
	if err := registry.Complete(requestID, call.PluginID, call.InstanceID, call.Operation); err != nil {
		return Response{}, err
	}

	dispatcher.mu.Lock()
	events := append([]json.RawMessage(nil), dispatcher.events...)
	dispatcher.mu.Unlock()

	return Response{
		RequestID: requestID,
		Output:    json.RawMessage(outBytes),
		Events:    events,
	}, nil
}

func mapGuestErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ErrTimeout
	}
	return fmt.Errorf("%w: %v", ErrMemoryLimit, err)
}

// truncateGuestMessage shortens a plugin-supplied message to at most n bytes
// without cutting a UTF-8 encoding in half, so the error text stays valid.
func truncateGuestMessage(msg string, n int) string {
	if len(msg) <= n {
		return msg
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut]
}

func allocGuest(ctx context.Context, mod api.Module, size uint32) (uint32, error) {
	res, err := mod.ExportedFunction("falco_alloc").Call(ctx, uint64(size))
	if err != nil {
		return 0, err
	}
	ptr := uint32(res[0])
	if ptr == 0 {
		return 0, ErrMemoryLimit
	}
	return ptr, nil
}

func freeGuestPtr(mod api.Module, ptr uint32) {
	if ptr == 0 {
		return
	}
	_, _ = mod.ExportedFunction("falco_free").Call(context.Background(), uint64(ptr))
}

// boolUint64 encodes a boolean for the WASM reactor's numeric ABI.
func boolUint64(value bool) uint64 {
	if value {
		return 1
	}
	return 0
}

func writeGuestBytes(ctx context.Context, mod api.Module, data []byte) (uint32, error) {
	ptr, err := allocGuest(ctx, mod, uint32(len(data)))
	if err != nil {
		return 0, err
	}
	if !mod.Memory().Write(ptr, data) {
		freeGuestPtr(mod, ptr)
		return 0, ErrMemoryLimit
	}
	return ptr, nil
}

// installLockedWASI provides only minimal non-filesystem WASI stubs needed by wasi-libc.
// File descriptor operations fail with EBADF so zero filesystem or stdio access exists.
func installLockedWASI(ctx context.Context, rt wazero.Runtime) error {
	const (
		errnoSuccess = 0
		errnoBadF    = 8
		errnoFault   = 21
		errnoInval   = 28
	)
	_, err := rt.NewHostModuleBuilder("wasi_snapshot_preview1").
		NewFunctionBuilder().WithFunc(func(_ context.Context, m api.Module, clockID uint32, _ uint64, timePtr uint32) uint32 {
		if clockID > 3 {
			return errnoInval
		}
		now := uint64(time.Now().UTC().UnixNano())
		if !m.Memory().WriteUint64Le(timePtr, now) {
			return errnoFault
		}
		return errnoSuccess
	}).Export("clock_time_get").
		NewFunctionBuilder().WithFunc(func(context.Context, api.Module, uint32) uint32 {
		return errnoBadF
	}).Export("fd_close").
		NewFunctionBuilder().WithFunc(func(context.Context, api.Module, uint32, uint32) uint32 {
		return errnoBadF
	}).Export("fd_fdstat_get").
		NewFunctionBuilder().WithFunc(func(context.Context, api.Module, uint32, uint64, uint32, uint32) uint32 {
		return errnoBadF
	}).Export("fd_seek").
		NewFunctionBuilder().WithFunc(func(context.Context, api.Module, uint32, uint32, uint32, uint32) uint32 {
		return errnoBadF
	}).Export("fd_write").
		NewFunctionBuilder().WithFunc(func(_ context.Context, m api.Module, bufPtr, bufLen uint32) uint32 {
		if bufLen > 64<<10 {
			return errnoInval
		}
		buf, ok := m.Memory().Read(bufPtr, bufLen)
		if !ok {
			return errnoFault
		}
		if _, err := rand.Read(buf); err != nil {
			return errnoFault
		}
		return errnoSuccess
	}).Export("random_get").
		Instantiate(ctx)
	return err
}

// installFalcoHost exposes the bounded host_call and interrupt-check bridge to the guest.
func installFalcoHost(ctx context.Context, rt wazero.Runtime) error {
	_, err := rt.NewHostModuleBuilder("falco").
		NewFunctionBuilder().WithFunc(func(ctx context.Context, _ api.Module) int32 {
		if ctx.Err() != nil {
			return 1
		}
		if d, ok := ctx.Value(dispatcherContextKey{}).(*callDispatcher); ok && d != nil && d.fatal() != nil {
			return 1
		}
		return 0
	}).Export("should_interrupt").
		NewFunctionBuilder().WithFunc(func(ctx context.Context, mod api.Module,
		opPtr, opLen, reqPtr, reqLen, respPtrOut, respLenOut uint32) int32 {
		d, ok := ctx.Value(dispatcherContextKey{}).(*callDispatcher)
		if !ok || d == nil {
			return -1
		}
		if opLen == 0 || opLen > 128 || reqLen > 4<<20 {
			return -1
		}
		opBytes, ok := mod.Memory().Read(opPtr, opLen)
		if !ok {
			return -1
		}
		var reqBytes []byte
		if reqLen > 0 {
			raw, ok := mod.Memory().Read(reqPtr, reqLen)
			if !ok {
				return -1
			}
			reqBytes = append([]byte(nil), raw...)
		}
		resp, catchable, fatal := d.dispatch(string(opBytes), reqBytes)
		if fatal != nil {
			return -1
		}
		if catchable != "" {
			d.recordCatchable(catchable)
			writeHostError(ctx, mod, catchable, respPtrOut, respLenOut)
			return 1
		}
		if len(resp) > 0 {
			ptr, err := writeGuestBytes(ctx, mod, resp)
			if err != nil {
				return -1
			}
			if !mod.Memory().WriteUint32Le(respPtrOut, ptr) || !mod.Memory().WriteUint32Le(respLenOut, uint32(len(resp))) {
				freeGuestPtr(mod, ptr)
				return -1
			}
		}
		return 0
	}).Export("host_call").
		Instantiate(ctx)
	return err
}

func writeHostError(ctx context.Context, mod api.Module, msg string, ptrOut, lenOut uint32) {
	if msg == "" {
		return
	}
	msg = truncateGuestMessage(msg, 4096)
	ptr, err := writeGuestBytes(ctx, mod, []byte(msg))
	if err != nil {
		return
	}
	if !mod.Memory().WriteUint32Le(ptrOut, ptr) || !mod.Memory().WriteUint32Le(lenOut, uint32(len(msg))) {
		freeGuestPtr(mod, ptr)
	}
}
