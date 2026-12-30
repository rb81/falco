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

// CheckSource loads code inside the same locked-down runtime that runs plugins
// and asks for an operation that does not exist. A plugin that loads cleanly
// answers "missing operation", which is success here. Syntax errors, failures
// while loading and loops that never end are reported as ErrNotLoadable. The
// plugin gets no permissions, so loading it can reach nothing.
func CheckSource(ctx context.Context, eng Engine, code string) error {
	_, err := eng.Call(ctx, Call{
		PluginID: "load-check", InstanceID: "load-check", Code: code,
		Operation: "falco_load_check", Request: map[string]any{},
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
		if strings.Contains(msg, "plugin operation is missing or not a function") {
			return nil
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("%w: %s", ErrNotLoadable, msg)
	default:
		return err
	}
}

// moduleCheckPrelude is evaluated before a voice module's code during
// CheckModule. A module runs in the browser voice frame, not in the plugin
// sandbox, so the prelude shapes the sandbox like the frame's load
// environment: it provides the one global the frame gives a module at load
// time (FalcoVoice with its register function) and records what the module
// registers, so the check operation can inspect it.
const moduleCheckPrelude = `globalThis.FalcoVoice = {
  register(m) { globalThis.__falcoModuleCheckRegistered = m; },
};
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
	default:
		return err
	}
}
