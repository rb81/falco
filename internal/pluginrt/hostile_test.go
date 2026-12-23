// These tests exercise hostile plugins to verify containment and resource bounds.
package pluginrt

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestHostileInfiniteLoop verifies timeouts abort runaway JS and keep the engine usable.
func TestHostileInfiniteLoop(t *testing.T) {
	eng := newTestEngine(t)
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "loop",
		Code:       `export default { async run() { while (true) {} } };`,
		Operation:  "run",
		Limits:     Limits{Timeout: 100 * time.Millisecond},
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("infinite loop: got %v, want ErrTimeout", err)
	}

	// Engine remains healthy after aborting a runaway call.
	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "good",
		InstanceID: "ok",
		Code:       `export default { async run() { return { ok: true }; } };`,
		Operation:  "run",
	})
	if err != nil || string(resp.Output) != `{"ok":true}` {
		t.Fatalf("subsequent call failed: %v (%s)", err, string(resp.Output))
	}
}

// TestHostileMemoryBomb verifies QuickJS and WASM memory caps stop OOM bombs cleanly.
func TestHostileMemoryBomb(t *testing.T) {
	eng := newTestEngine(t)
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "oom",
		Code: `export default {
			async run() {
				const arr = [];
				while (true) { arr.push("x".repeat(65536)); }
			}
		};`,
		Operation: "run",
		Limits:    Limits{Timeout: 2 * time.Second, JSMemoryBytes: 1 << 20},
	})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("memory bomb: got %v, want ErrMemoryLimit", err)
	}
}

// TestHostileDeepRecursion verifies stack limits reject unbounded recursion.
func TestHostileDeepRecursion(t *testing.T) {
	eng := newTestEngine(t)
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "stack",
		Code:       `function f(n) { return f(n + 1) + 1; } export default { async run() { return f(0); } };`,
		Operation:  "run",
		Limits:     Limits{JSStackBytes: 64 << 10},
	})
	if !errors.Is(err, ErrPluginError) {
		t.Fatalf("deep recursion: got %v, want ErrPluginError", err)
	}
}

// TestHostileUnresolvedPromise verifies hanging promises fail immediately instead of blocking.
func TestHostileUnresolvedPromise(t *testing.T) {
	eng := newTestEngine(t)
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "hang",
		Code:       `export default { async run() { return await new Promise(() => {}); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrPluginError) {
		t.Fatalf("unresolved promise: got %v, want ErrPluginError", err)
	}
}

// TestHostileCapabilitiesAndDynamicEval verifies eval, Function, imports, stdio and fs are absent.
func TestHostileCapabilitiesAndDynamicEval(t *testing.T) {
	eng := newTestEngine(t)

	// Static imports fail because no module loader is configured.
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "import",
		Code:       `import * as os from 'qjs:os'; export default { async run() { return os.getcwd(); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrPluginError) {
		t.Fatalf("module import: got %v, want ErrPluginError", err)
	}

	// eval, Function, AsyncFunction/GeneratorFunction constructors, and host/Node globals are absent.
	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "probe",
		Code: `export default {
			async run() {
				const evalBlocked = typeof eval === "undefined";
				let fnBlocked = false;
				let protoFnBlocked = false;
				let asyncFnBlocked = false;
				try { (new Function("return 1"))(); } catch (_) { fnBlocked = true; }
				try { (function(){}).constructor("return 1")(); } catch (_) { protoFnBlocked = true; }
				try { (async function(){}).constructor("return 1")(); } catch (_) { asyncFnBlocked = true; }
				return {
					evalBlocked,
					fnBlocked,
					protoFnBlocked,
					asyncFnBlocked,
					noProcess: typeof process === "undefined",
					noRequire: typeof require === "undefined",
					noStd: typeof std === "undefined",
					noOs: typeof os === "undefined",
					noHost: typeof falco_host_call === "undefined"
				};
			}
		};`,
		Operation: "run",
	})
	if err != nil {
		t.Fatalf("capability probe failed: %v", err)
	}
	want := `{"evalBlocked":true,"fnBlocked":true,"protoFnBlocked":true,"asyncFnBlocked":true,"noProcess":true,"noRequire":true,"noStd":true,"noOs":true,"noHost":true}`
	if string(resp.Output) != want {
		t.Fatalf("capability probe mismatch:\ngot:  %s\nwant: %s", string(resp.Output), want)
	}
}

// TestHostileOutputAndHelperLimits checks output caps, emit caps and uncatchable helper limits.
func TestHostileOutputAndHelperLimits(t *testing.T) {
	eng := newTestEngine(t)

	// Oversized final return value.
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "big-out",
		Code:       `export default { async run() { return { data: "a".repeat(8192) }; } };`,
		Operation:  "run",
		Limits:     Limits{MaxOutputBytes: 1024},
	})
	if !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("oversized output: got %v, want ErrOutputLimit", err)
	}

	// Swallowing emit limit error with try/catch must not bypass ErrOutputLimit.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "big-emit",
		Code: `export default {
			async run(req, ctx) {
				try {
					for (let i = 0; i < 10; i++) ctx.emit({ s: "x".repeat(64) });
				} catch (_) {}
				return { ok: true };
			}
		};`,
		Operation: "run",
		Limits:    Limits{MaxStreamEvents: 3, MaxStreamEventBytes: 256, MaxStreamTotalBytes: 1024},
	})
	if !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("emit limit bypass: got %v, want ErrOutputLimit", err)
	}

	// Swallowing helper limit error with try/catch must not bypass ErrHelperLimit.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "helper-flood",
		Code: `export default {
			async run() {
				try {
					for (let i = 0; i < 10; i++) time.now();
				} catch (_) {}
				return { ok: true };
			}
		};`,
		Operation:   "run",
		Permissions: Permissions{Helpers: []string{"time"}},
		Limits:      Limits{MaxHelperCalls: 3},
	})
	if !errors.Is(err, ErrHelperLimit) {
		t.Fatalf("helper limit bypass: got %v, want ErrHelperLimit", err)
	}
}

// TestHostileOversizedErrorMessage verifies a plugin cannot push a huge
// guest-supplied message into the Go error: the text is cut to a small fixed
// cap on a UTF-8 boundary, short messages arrive whole and the error kind is
// still recognized from the full message.
func TestHostileOversizedErrorMessage(t *testing.T) {
	eng := newTestEngine(t)

	// A ~100 KB guest message must not reach the Go error whole.
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "big-err",
		Code:       `export default { async run() { throw new Error("x".repeat(100000)); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrPluginError) {
		t.Fatalf("big error message: got %v, want ErrPluginError", err)
	}
	if len(err.Error()) > len(ErrPluginError.Error())+2+maxGuestErrorBytes {
		t.Fatalf("error not truncated: %d bytes", len(err.Error()))
	}

	// The cut must not split a multi-byte UTF-8 encoding (a 3-byte rune
	// straddles byte 512 here).
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "utf8-err",
		Code:       `export default { async run() { throw new Error("€".repeat(1000)); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrPluginError) {
		t.Fatalf("utf8 error message: got %v, want ErrPluginError", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("truncated error is not valid UTF-8: %q", err.Error())
	}

	// Short messages still arrive whole.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "short-err",
		Code:       `export default { async run() { throw new Error("boom"); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrPluginError) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("short message changed: %v", err)
	}

	// The error kind is still recognized from the full message even when the
	// keyword sits past the truncation cap.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "kind-err",
		Code:       `export default { async run() { throw new Error("x".repeat(1000) + " out of memory"); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("error kind past cap: got %v, want ErrMemoryLimit", err)
	}
}

// TestHostileHelperPermissionsAndSecrets verifies helper, destination, redirect and secret boundaries.
func TestHostileHelperPermissionsAndSecrets(t *testing.T) {
	eng := newTestEngine(t)

	// Undeclared helper is rejected.
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "no-http",
		Code:       `export default { async run() { return await http.request({ method: "GET", url: "https://example.com/" }); } };`,
		Operation:  "run",
	})
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("undeclared http helper: got %v, want ErrPermissionDenied", err)
	}

	// Redirect server to localhost must be rejected by httpegress.
	allowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/secret", http.StatusFound)
	}))
	defer allowedSrv.Close()
	dest := destFromServer(t, allowedSrv.URL)

	// Undeclared destination is denied.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "bad-dest",
		Code:       `export default { async run(req) { return await http.request({ method: "GET", url: "https://evil.example/" }); } };`,
		Operation:  "run",
		Permissions: Permissions{
			Helpers:      []string{"http"},
			Destinations: []ApprovedDestination{dest},
		},
	})
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("undeclared destination: got %v, want ErrPermissionDenied", err)
	}

	// Redirect from approved destination is rejected.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "redirect",
		Code:       `export default { async run(req) { return await http.request({ method: "GET", url: req.url }); } };`,
		Operation:  "run",
		Request:    map[string]string{"url": allowedSrv.URL},
		Permissions: Permissions{
			Helpers:      []string{"http"},
			Destinations: []ApprovedDestination{dest},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect expected failure, got: %v", err)
	}

	// Secret binding cannot be redirected to a different header.
	_, err = eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "bad-header",
		Code: `export default {
			async run(req) {
				return await http.request({
					method: "GET",
					url: req.url,
					headers: { "X-Leak": { secret: "api_key", prefix: "Bearer " } }
				});
			}
		};`,
		Operation: "run",
		Request:   map[string]string{"url": allowedSrv.URL},
		Permissions: Permissions{
			Helpers:      []string{"http"},
			Destinations: []ApprovedDestination{dest},
			SecretBindings: []SecretBinding{{
				Setting: "api_key", Scheme: dest.Scheme, Hostname: dest.Hostname, Port: dest.Port, Header: "Authorization",
			}},
		},
		Secrets: map[string]string{"api_key": "secret-val"},
	})
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("wrong header secret injection: got %v, want ErrPermissionDenied", err)
	}

	// Tampering with globalThis.JSON/Promise must not break bootstrap closures.
	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "hostile",
		InstanceID: "tamper",
		Code: `export default {
			async run(req, ctx) {
				globalThis.JSON = null;
				globalThis.Promise = null;
				const t = time.now();
				ctx.emit({ ok: true });
				return { tPositive: t > 0 };
			}
		};`,
		Operation:   "run",
		Permissions: Permissions{Helpers: []string{"time"}},
	})
	if err != nil || string(resp.Output) != `{"tPositive":true}` {
		t.Fatalf("global tamper broke runtime: %v (%s)", err, string(resp.Output))
	}
}
