// This file checks that a plugin's source loads, without running any of its
// operations. It is used to vet a plugin the user is about to add.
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
