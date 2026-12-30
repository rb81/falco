// This file checks that a plugin's source and a browser voice module load,
// without running any of their operations. It is used to vet a plugin the
// user is about to add.
package pluginrt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CheckTimeout bounds how long loading a plugin may take during CheckSource.
const CheckTimeout = 3 * time.Second

// ErrNotLoadable means the plugin's source is not valid JavaScript or fails
// when it loads. The error text says why, without echoing any plugin data.
var ErrNotLoadable = errors.New("pluginrt: the plugin does not load")

// missingOperationText is the sentence the reactor returns when the code
// loaded cleanly but the asked operation does not exist. Matching it only
// decides whether the second probe runs; a pass always requires a real call
// result (rc == 0), which needs the module to have evaluated without
// throwing — something a load-time thrower cannot forge.
const missingOperationText = "plugin operation is missing or not a function"

// loadCheckPostlude is appended to the plugin's code for the first probe. It
// exports the operation that probe asks for, which the reactor dispatches for
// plugins that use named exports. A plugin that throws while loading never
// reaches the postlude, and one that exports the same name fails to evaluate
// (duplicate export), so both fail the check. The name is reserved for the
// check.
const loadCheckPostlude = `
export function falco_load_check() { return { ok: true }; }
`

// CheckSource loads code inside the same locked-down runtime that runs plugins
// and proves the load with a real operation call, never with an error text.
// The first probe appends a postlude exporting the check operation (plugins
// with named exports answer it); the second asks the default export for an
// inherited property every object has (plugins with a default export ignore
// named exports, so the first probe cannot see the postlude there). Syntax
// errors, failures while loading and loops that never end are reported as
// ErrNotLoadable. The plugin gets no permissions, so loading it can reach
// nothing.
func CheckSource(ctx context.Context, eng Engine, code string) error {
	err := callLoadProbe(ctx, eng, code+loadCheckPostlude, "falco_load_check")
	if err == nil {
		return nil
	}
	if !isMissingOperation(err) {
		return notLoadable(err)
	}
	err = callLoadProbe(ctx, eng, code, "toString")
	if err == nil {
		return nil
	}
	return notLoadable(err)
}

// callLoadProbe runs one load probe: the code with the given operation.
func callLoadProbe(ctx context.Context, eng Engine, code, operation string) error {
	_, err := eng.Call(ctx, Call{
		PluginID: "load-check", InstanceID: "load-check", Code: code,
		Operation: operation, Request: map[string]any{},
		Limits: Limits{Timeout: CheckTimeout},
	})
	return err
}

// isMissingOperation reports whether the probe failed because the operation
// does not exist on a cleanly loaded module, rather than because loading
// failed. The text match only selects the second probe; it never passes one.
func isMissingOperation(err error) bool {
	if !errors.Is(err, ErrPluginError) {
		return false
	}
	msg := strings.TrimPrefix(err.Error(), ErrPluginError.Error()+": ")
	return strings.Contains(msg, missingOperationText)
}

// notLoadable maps a probe failure to ErrNotLoadable with a short reason.
func notLoadable(err error) error {
	switch {
	case errors.Is(err, ErrTimeout):
		return fmt.Errorf("%w: it did not finish loading within %s", ErrNotLoadable, CheckTimeout)
	case errors.Is(err, ErrMemoryLimit):
		return fmt.Errorf("%w: it needs more memory than a plugin may use", ErrNotLoadable)
	case errors.Is(err, ErrPluginError):
		msg := strings.TrimPrefix(err.Error(), ErrPluginError.Error()+": ")
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("%w: %s", ErrNotLoadable, msg)
	case errors.Is(err, ErrInvalidCall):
		return err
	default:
		// A limit the host enforced while loading (for example the event cap)
		// still means the plugin does not load cleanly.
		return fmt.Errorf("%w: %v", ErrNotLoadable, err)
	}
}

// moduleCheckPrelude is evaluated before a voice module's code during
// CheckModule. A module runs in the browser voice frame, not in the plugin
// sandbox, so the prelude shapes the sandbox like the frame's load
// environment: it provides the one global the frame gives a module at load
// time (FalcoVoice with its register function) and records what the module
// registers, so the check operation can inspect it. Both globals are installed
// non-writable and non-configurable and the recording stays in a closure, so
// the module under check cannot forge a registration by writing the flag
// itself or replacing FalcoVoice; it can only use register, which is what the
// frame offers too.
const moduleCheckPrelude = `(() => {
  let registered = null;
  Object.defineProperty(globalThis, "__falcoModuleCheckRegistered", {
    get() { return registered; },
    configurable: false,
  });
  Object.defineProperty(globalThis, "FalcoVoice", {
    value: Object.freeze({ register(m) { registered = m; } }),
    writable: false,
    configurable: false,
  });
})();
`

// moduleCheckPostlude is evaluated after a voice module's code during
// CheckModule. It exports the operation the check calls: it validates what
// the module registered against the kind its metadata declares and returns a
// small result, or throws a plain sentence saying what is wrong.
const moduleCheckPostlude = `
export default {
  falco_module_check(req) {
    const m = globalThis.__falcoModuleCheckRegistered;
    if (!m) throw new Error("the module never called FalcoVoice.register");
    if (m.kind !== req.kind) {
      throw new Error("the module registers kind " + JSON.stringify(m.kind) + ", not the declared " + req.kind);
    }
    if (typeof m.init !== "function") throw new Error("the module's registration has no init function");
    const op = req.kind === "tts" ? "speak" : "transcribe";
    if (typeof m[op] !== "function") throw new Error("the module's registration has no " + op + " function");
    return { ok: true };
  },
};
`

// CheckModule loads a browser voice module the way the voice frame loads it:
// with the frame's FalcoVoice global present, then asks the check operation
// to validate what the module registered against the kind the metadata
// declares ("tts" or "stt"). Syntax errors, failures while loading, a module
// that never registers, and a registration that does not match the
// declaration are reported as ErrNotLoadable. Like CheckSource, the module
// gets no permissions, so loading it can reach nothing.
func CheckModule(ctx context.Context, eng Engine, code, kind string) error {
	_, err := eng.Call(ctx, Call{
		PluginID: "module-check", InstanceID: "module-check",
		Code:      moduleCheckPrelude + code + moduleCheckPostlude,
		Operation: "falco_module_check", Request: map[string]any{"kind": kind},
		Limits: Limits{Timeout: CheckTimeout},
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTimeout):
		return fmt.Errorf("%w: it did not finish loading within %s", ErrNotLoadable, CheckTimeout)
	case errors.Is(err, ErrMemoryLimit):
		return fmt.Errorf("%w: it needs more memory than a plugin may use", ErrNotLoadable)
	case errors.Is(err, ErrPluginError):
		msg := strings.TrimPrefix(err.Error(), ErrPluginError.Error()+": ")
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("%w: %s", ErrNotLoadable, msg)
	case errors.Is(err, ErrInvalidCall):
		return err
	default:
		return fmt.Errorf("%w: %v", ErrNotLoadable, err)
	}
}
