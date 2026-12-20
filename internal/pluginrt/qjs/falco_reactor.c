/*
 * Restricted QuickJS-ng WASI reactor for Falco plugin containment.
 *
 * Exposes an isolated per-invocation entrypoint without filesystem, process,
 * network, module-loader, or dynamic-eval intrinsics.
 */

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#include "quickjs.h"

#define FALCO_MAX_ALLOC (16u * 1024u * 1024u)

/* Host imports provided by Go through wazero under the "falco" module. */
__attribute__((import_module("falco"), import_name("host_call")))
extern int32_t falco_host_call(
    uint32_t op_ptr, uint32_t op_len,
    uint32_t req_ptr, uint32_t req_len,
    uint32_t resp_ptr_out, uint32_t resp_len_out);

__attribute__((import_module("falco"), import_name("should_interrupt")))
extern int32_t falco_should_interrupt(void);

/* Allocates bounded guest memory for host-to-guest transfers. */
__attribute__((export_name("falco_alloc")))
uint32_t falco_alloc(uint32_t size)
{
    if (size == 0 || size > FALCO_MAX_ALLOC) {
        return 0;
    }
    return (uint32_t)(uintptr_t)malloc((size_t)size);
}

/* Releases guest memory previously allocated by falco_alloc or falco_run. */
__attribute__((export_name("falco_free")))
void falco_free(uint32_t ptr)
{
    if (ptr != 0) {
        free((void *)(uintptr_t)ptr);
    }
}

/* Interrupts JS execution when the host cancels or times out the call. */
static int falco_interrupt_handler(JSContext *ctx, void *opaque)
{
    (void)ctx;
    (void)opaque;
    return falco_should_interrupt() != 0 ? 1 : 0;
}

/* Bridges JS helper requests to the Go host_call import. */
static JSValue js_falco_host_call(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv)
{
    (void)this_val;
    if (argc < 1) {
        return JS_ThrowTypeError(ctx, "host_call requires an operation name");
    }
    size_t op_len = 0;
    const char *op_str = JS_ToCStringLen(ctx, &op_len, argv[0]);
    if (!op_str) {
        return JS_EXCEPTION;
    }

    const char *req_str = "";
    size_t req_len = 0;
    if (argc >= 2 && !JS_IsUndefined(argv[1]) && !JS_IsNull(argv[1])) {
        req_str = JS_ToCStringLen(ctx, &req_len, argv[1]);
        if (!req_str) {
            JS_FreeCString(ctx, op_str);
            return JS_EXCEPTION;
        }
    }

    uint32_t resp_ptr = 0;
    uint32_t resp_len = 0;
    int32_t rc = falco_host_call(
        (uint32_t)(uintptr_t)op_str, (uint32_t)op_len,
        (uint32_t)(uintptr_t)req_str, (uint32_t)req_len,
        (uint32_t)(uintptr_t)&resp_ptr, (uint32_t)(uintptr_t)&resp_len);

    JS_FreeCString(ctx, op_str);
    if (argc >= 2 && !JS_IsUndefined(argv[1]) && !JS_IsNull(argv[1])) {
        JS_FreeCString(ctx, req_str);
    }

    if (rc < 0) {
        if (resp_ptr != 0) {
            free((void *)(uintptr_t)resp_ptr);
        }
        return JS_ThrowInternalError(ctx, "plugin call interrupted or aborted");
    }
    if (rc > 0) {
        JSValue err = JS_ThrowInternalError(ctx, "helper call failed");
        if (resp_ptr != 0 && resp_len > 0) {
            JS_FreeValue(ctx, err);
            JSValue msg = JS_NewStringLen(ctx, (const char *)(uintptr_t)resp_ptr, resp_len);
            free((void *)(uintptr_t)resp_ptr);
            if (!JS_IsException(msg)) {
                JSValue err_obj = JS_NewError(ctx);
                if (!JS_IsException(err_obj)) {
                    JS_SetPropertyStr(ctx, err_obj, "message", msg);
                    return JS_Throw(ctx, err_obj);
                }
                JS_FreeValue(ctx, msg);
            }
            return JS_ThrowInternalError(ctx, "helper call failed");
        }
        if (resp_ptr != 0) {
            free((void *)(uintptr_t)resp_ptr);
        }
        return err;
    }

    if (resp_ptr == 0 || resp_len == 0) {
        if (resp_ptr != 0) {
            free((void *)(uintptr_t)resp_ptr);
        }
        return JS_NewStringLen(ctx, "null", 4);
    }

    JSValue out = JS_NewStringLen(ctx, (const char *)(uintptr_t)resp_ptr, resp_len);
    free((void *)(uintptr_t)resp_ptr);
    return out;
}

/* Creates a QuickJS context; JS dynamic eval/Function are disabled by bootstrap before plugin code runs. */
static JSContext *new_restricted_context(JSRuntime *rt)
{
    JSContext *ctx = JS_NewContextRaw(rt);
    if (!ctx) {
        return NULL;
    }
    if (JS_AddIntrinsicBaseObjects(ctx) ||
        JS_AddIntrinsicDate(ctx) ||
        JS_AddIntrinsicEval(ctx) ||
        JS_AddIntrinsicRegExp(ctx) ||
        JS_AddIntrinsicJSON(ctx) ||
        JS_AddIntrinsicProxy(ctx) ||
        JS_AddIntrinsicMapSet(ctx) ||
        JS_AddIntrinsicTypedArrays(ctx) ||
        JS_AddIntrinsicPromise(ctx) ||
        JS_AddIntrinsicBigInt(ctx) ||
        JS_AddIntrinsicWeakRef(ctx) ||
        JS_AddIntrinsicDOMException(ctx) ||
        JS_AddIntrinsicAToB(ctx)) {
        JS_FreeContext(ctx);
        return NULL;
    }
    return ctx;
}

/* Copies UTF-8 text into a newly allocated guest buffer for the host to read. */
static int write_out_bytes(const char *data, size_t len, uint32_t max_len, uint32_t *out_ptr, uint32_t *out_len)
{
    if (len > (size_t)max_len || len > (size_t)FALCO_MAX_ALLOC) {
        return -1;
    }
    size_t alloc_len = len > 0 ? len : 1;
    char *buf = (char *)malloc(alloc_len);
    if (!buf) {
        return -1;
    }
    if (len > 0) {
        memcpy(buf, data, len);
    }
    *out_ptr = (uint32_t)(uintptr_t)buf;
    *out_len = (uint32_t)len;
    return 0;
}

/* Extracts an exception message cleanly without relying on stdio. */
static void write_js_exception(JSContext *ctx, uint32_t max_len, uint32_t *out_ptr, uint32_t *out_len)
{
    JSValue exc = JS_GetException(ctx);
    const char *fallback = "plugin raised an error";
    JSValue msg_val = JS_UNDEFINED;
    if (JS_IsObject(exc)) {
        JSValue name_val = JS_GetPropertyStr(ctx, exc, "name");
        JSValue prop_val = JS_GetPropertyStr(ctx, exc, "message");
        const char *name_s = JS_ToCString(ctx, name_val);
        const char *prop_s = JS_ToCString(ctx, prop_val);
        if (name_s && prop_s && *prop_s) {
            size_t nlen = strlen(name_s);
            size_t plen = strlen(prop_s);
            if (nlen + 2 + plen <= max_len && nlen + 2 + plen <= FALCO_MAX_ALLOC) {
                char *buf = (char *)malloc(nlen + 2 + plen);
                if (buf) {
                    memcpy(buf, name_s, nlen);
                    buf[nlen] = ':';
                    buf[nlen + 1] = ' ';
                    memcpy(buf + nlen + 2, prop_s, plen);
                    *out_ptr = (uint32_t)(uintptr_t)buf;
                    *out_len = (uint32_t)(nlen + 2 + plen);
                    JS_FreeCString(ctx, name_s);
                    JS_FreeCString(ctx, prop_s);
                    JS_FreeValue(ctx, name_val);
                    JS_FreeValue(ctx, prop_val);
                    JS_FreeValue(ctx, exc);
                    return;
                }
            }
        }
        if (name_s) JS_FreeCString(ctx, name_s);
        if (prop_s) JS_FreeCString(ctx, prop_s);
        JS_FreeValue(ctx, name_val);
        JS_FreeValue(ctx, prop_val);
    }
    msg_val = JS_ToString(ctx, exc);
    size_t len = 0;
    const char *str = JS_ToCStringLen(ctx, &len, msg_val);
    if (str && len > 0) {
        if (write_out_bytes(str, len, max_len, out_ptr, out_len) == 0) {
            JS_FreeCString(ctx, str);
            JS_FreeValue(ctx, msg_val);
            JS_FreeValue(ctx, exc);
            return;
        }
    }
    if (str) JS_FreeCString(ctx, str);
    JS_FreeValue(ctx, msg_val);
    JS_FreeValue(ctx, exc);
    (void)write_out_bytes(fallback, strlen(fallback), max_len, out_ptr, out_len);
}

/* Drains the microtask queue and checks for host interruption. */
static int drain_jobs(JSRuntime *rt, JSContext *ctx)
{
    JSContext *job_ctx = NULL;
    int rc;
    while ((rc = JS_ExecutePendingJob(rt, &job_ctx)) > 0) {
        if (falco_should_interrupt() != 0) {
            JS_ThrowInternalError(ctx, "plugin call interrupted");
            return -1;
        }
    }
    return rc < 0 ? -1 : 0;
}

/* Resolves a sync or Promise return value after draining pending jobs. */
static int resolve_result(JSRuntime *rt, JSContext *ctx, JSValue val, JSValue *resolved)
{
    if (JS_IsException(val)) {
        return -1;
    }
    if (drain_jobs(rt, ctx) < 0) {
        JS_FreeValue(ctx, val);
        return -1;
    }
    JSPromiseStateEnum state = JS_PromiseState(ctx, val);
    if (state == JS_PROMISE_NOT_A_PROMISE) {
        *resolved = val;
        return 0;
    }
    if (state == JS_PROMISE_FULFILLED) {
        *resolved = JS_PromiseResult(ctx, val);
        JS_FreeValue(ctx, val);
        return 0;
    }
    if (state == JS_PROMISE_REJECTED) {
        JSValue reason = JS_PromiseResult(ctx, val);
        JS_PromiseMarkAsHandled(ctx, val);
        JS_FreeValue(ctx, val);
        JS_Throw(ctx, reason);
        return -1;
    }
    JS_FreeValue(ctx, val);
    JS_ThrowInternalError(ctx, "plugin returned an unresolved promise");
    return -1;
}

/*
 * JS bootstrap runs before untrusted plugin code. It captures the native host
 * bridge in a lexical closure, exposes frozen global helper objects, and
 * returns the per-call ctx object.
 */
static const char *falco_bootstrap_js =
"(function(hostCall, deadlineMs, filesEnabled) {\n"
"  const stringify = JSON.stringify;\n"
"  const parse = JSON.parse;\n"
"  const PromiseCtor = Promise;\n"
"  const Uint8 = Uint8Array;\n"
"  const TypeErr = TypeError;\n"
"  const b64Chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';\n"
"  const b64Rev = new Int16Array(256).fill(-1);\n"
"  for (let i = 0; i < b64Chars.length; i++) b64Rev[b64Chars.charCodeAt(i)] = i;\n"
"  function utf8Encode(str) {\n"
"    const out = [];\n"
"    for (let i = 0; i < str.length; i++) {\n"
"      let c = str.charCodeAt(i);\n"
"      if (c < 0x80) { out.push(c); }\n"
"      else if (c < 0x800) { out.push(0xc0 | (c >> 6), 0x80 | (c & 0x3f)); }\n"
"      else if (c >= 0xd800 && c <= 0xdbff && i + 1 < str.length) {\n"
"        const c2 = str.charCodeAt(++i);\n"
"        const cp = 0x10000 + (((c & 0x3ff) << 10) | (c2 & 0x3ff));\n"
"        out.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));\n"
"      } else { out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 0x3f), 0x80 | (c & 0x3f)); }\n"
"    }\n"
"    return new Uint8(out);\n"
"  }\n"
"  function toBase64(bytes) {\n"
"    let out = '';\n"
"    for (let i = 0; i < bytes.length; i += 3) {\n"
"      const a = bytes[i];\n"
"      const b = i + 1 < bytes.length ? bytes[i + 1] : 0;\n"
"      const c = i + 2 < bytes.length ? bytes[i + 2] : 0;\n"
"      const n = (a << 16) | (b << 8) | c;\n"
"      out += b64Chars[(n >> 18) & 63] + b64Chars[(n >> 12) & 63] +\n"
"        (i + 1 < bytes.length ? b64Chars[(n >> 6) & 63] : '=') +\n"
"        (i + 2 < bytes.length ? b64Chars[n & 63] : '=');\n"
"    }\n"
"    return out;\n"
"  }\n"
"  function fromBase64(s) {\n"
"    let len = s.length;\n"
"    while (len > 0 && s[len - 1] === '=') len--;\n"
"    const out = new Uint8((len * 3) >> 2);\n"
"    let p = 0;\n"
"    for (let i = 0; i < len; i += 4) {\n"
"      const a = b64Rev[s.charCodeAt(i)];\n"
"      const b = b64Rev[s.charCodeAt(i + 1)];\n"
"      const c = i + 2 < len ? b64Rev[s.charCodeAt(i + 2)] : 0;\n"
"      const d = i + 3 < len ? b64Rev[s.charCodeAt(i + 3)] : 0;\n"
"      out[p++] = (a << 2) | (b >> 4);\n"
"      if (i + 2 < len) out[p++] = ((b & 15) << 4) | (c >> 2);\n"
"      if (i + 3 < len) out[p++] = ((c & 3) << 6) | d;\n"
"    }\n"
"    return out;\n"
"  }\n"
"  function encodeInput(v) {\n"
"    if (typeof v === 'string') return toBase64(utf8Encode(v));\n"
"    if (v instanceof Uint8) return toBase64(v);\n"
"    throw new TypeErr('expected string or Uint8Array');\n"
"  }\n"
"  function callSync(op, arg) {\n"
"    const payload = arg === undefined ? '' : stringify(arg);\n"
"    if (payload === undefined) throw new TypeErr('helper argument must be JSON-serializable');\n"
"    return parse(hostCall(op, payload));\n"
"  }\n"
"  function callAsync(op, arg) {\n"
"    return new PromiseCtor((resolve, reject) => {\n"
"      try { resolve(callSync(op, arg)); } catch (e) { reject(e); }\n"
"    });\n"
"  }\n"
"  globalThis.http = Object.freeze({\n"
"    request(req) { return callAsync('http.request', req); },\n"
"    async stream(req, onChunk) {\n"
"      if (typeof onChunk !== 'function') throw new TypeErr('http.stream requires a callback function');\n"
"      const handle = await callAsync('http.stream_open', req);\n"
"      try {\n"
"        while (true) {\n"
"          const step = await callAsync('http.stream_next', { stream_id: handle.stream_id });\n"
"          if (step.done) return { status: handle.status, headers: handle.headers, bytes: step.bytes, truncated: step.truncated };\n"
"          await onChunk(step.data);\n"
"        }\n"
"      } finally {\n"
"        try { await callAsync('http.stream_close', { stream_id: handle.stream_id }); } catch (_) {}\n"
"      }\n"
"    },\n"
"  });\n"
"  globalThis.log = Object.freeze({\n"
"    info(msg, fields) { callSync('log', { level: 'info', message: String(msg), fields: fields === undefined ? null : fields }); },\n"
"    warn(msg, fields) { callSync('log', { level: 'warn', message: String(msg), fields: fields === undefined ? null : fields }); },\n"
"    error(msg, fields) { callSync('log', { level: 'error', message: String(msg), fields: fields === undefined ? null : fields }); },\n"
"  });\n"
"  globalThis.crypto = Object.freeze({\n"
"    sha256(data) { return fromBase64(callSync('crypto.sha256', { b64: encodeInput(data) }).b64); },\n"
"    hmacSha256(key, data) { return fromBase64(callSync('crypto.hmacSha256', { key_b64: encodeInput(key), data_b64: encodeInput(data) }).b64); },\n"
"    randomBytes(n) { return fromBase64(callSync('crypto.randomBytes', { length: n }).b64); },\n"
"  });\n"
"  globalThis.tcp = Object.freeze({\n"
"    async open(opts) {\n"
"      const h = await callAsync('tcp.open', { socket: String(opts && opts.socket) });\n"
"      const id = h.id;\n"
"      return Object.freeze({\n"
"        secure: h.secure,\n"
"        async readLine(timeoutMs) { const r = await callAsync('tcp.read_line', { id, timeout_ms: timeoutMs | 0 }); return r.timeout ? null : r.line; },\n"
"        async read(n, binary) { return (await callAsync('tcp.read', { id, n, binary: !!binary })).data; },\n"
"        async write(...parts) { await callAsync('tcp.write', { id, parts }); },\n"
"        async startTLS() { await callAsync('tcp.start_tls', { id }); },\n"
"        async close() { try { await callAsync('tcp.close', { id }); } catch (_) {} },\n"
"      });\n"
"    },\n"
"  });\n"
"  globalThis.time = Object.freeze({\n"
"    now() { return callSync('time.now').unix_ms; },\n"
"  });\n"
"  const state = Object.freeze({\n"
"    get(k) { return callSync('ctx.state.get', { key: String(k) }).value; },\n"
"    set(k, v) { callSync('ctx.state.set', { key: String(k), value: v === undefined ? null : v }); },\n"
"    delete(k) { return callSync('ctx.state.delete', { key: String(k) }).deleted; },\n"
"    keys() { return callSync('ctx.state.keys').keys; },\n"
"  });\n"
"  const records = Object.freeze({\n"
"    put(c, id, fields) { callSync('ctx.records.put', { collection: String(c), id: String(id), fields }); },\n"
"    get(c, id) { return callSync('ctx.records.get', { collection: String(c), id: String(id) }).fields; },\n"
"    delete(c, id) { return callSync('ctx.records.delete', { collection: String(c), id: String(id) }).deleted; },\n"
"    list(c, opts) { return callSync('ctx.records.list', { collection: String(c), after: opts && opts.after !== undefined ? String(opts.after) : '', limit: opts && opts.limit ? Number(opts.limit) : 0 }).records; },\n"
"  });\n"
"  const files = filesEnabled ? Object.freeze({\n"
"    execute() { return callAsync('ctx.files.execute'); },\n"
"  }) : undefined;\n"
"  const disabledCtor = function() { throw new EvalError('dynamic code evaluation is disabled'); };\n"
"  Object.defineProperty(globalThis, 'eval', { value: undefined, writable: false, configurable: false });\n"
"  Object.defineProperty(globalThis, 'Function', { value: disabledCtor, writable: false, configurable: false });\n"
"  for (const fn of [() => {}, async () => {}, function*() {}, async function*() {}]) {\n"
"    const proto = Object.getPrototypeOf(fn);\n"
"    if (proto && proto.constructor && proto.constructor !== disabledCtor) {\n"
"      Object.defineProperty(proto, 'constructor', { value: disabledCtor, writable: false, configurable: false });\n"
"    }\n"
"  }\n"
"  return Object.freeze({\n"
"    deadline: deadlineMs,\n"
"    cancelled() { return Boolean(callSync('ctx.cancelled').cancelled); },\n"
"    emit(ev) { callSync('ctx.emit', ev === undefined ? null : ev); },\n"
"    state,\n"
"    records,\n"
"    files,\n"
"  });\n"
"})";

/*
 * Executes one exported operation on a single-file ES module plugin.
 * Return codes:
 *   0: success, JSON bytes written to out_ptr/out_len
 *   1: JS exception or invalid return value, error UTF-8 written to out_ptr/out_len
 *  -1: fatal runtime/allocation error or host interruption
 */
__attribute__((export_name("falco_run")))
int32_t falco_run(
    uint32_t code_ptr, uint32_t code_len,
    uint32_t op_ptr, uint32_t op_len,
    uint32_t req_ptr, uint32_t req_len,
    double deadline_ms,
    uint32_t mem_limit, uint32_t stack_limit, uint32_t max_output,
    uint32_t files_enabled,
    uint32_t out_ptr_out, uint32_t out_len_out)
{
    uint32_t *out_ptr = (uint32_t *)(uintptr_t)out_ptr_out;
    uint32_t *out_len = (uint32_t *)(uintptr_t)out_len_out;
    if (!out_ptr || !out_len || code_ptr == 0 || code_len == 0 || op_ptr == 0 || op_len == 0) {
        return -1;
    }
    *out_ptr = 0;
    *out_len = 0;

    JSRuntime *rt = JS_NewRuntime();
    if (!rt) {
        return -1;
    }
    if (mem_limit > 0) {
        JS_SetMemoryLimit(rt, (size_t)mem_limit);
    }
    if (stack_limit > 0) {
        JS_SetMaxStackSize(rt, (size_t)stack_limit);
    }
    JS_SetInterruptHandler(rt, falco_interrupt_handler, NULL);

    JSContext *ctx = new_restricted_context(rt);
    if (!ctx) {
        JS_FreeRuntime(rt);
        return -1;
    }

    int32_t status = -1;
    JSValue bootstrap_fn = JS_Eval(ctx, falco_bootstrap_js, strlen(falco_bootstrap_js), "<bootstrap>", JS_EVAL_TYPE_GLOBAL);
    if (JS_IsException(bootstrap_fn)) {
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }
    JSValue host_fn = JS_NewCFunction(ctx, js_falco_host_call, "hostCall", 2);
    JSValue deadline_val = JS_NewFloat64(ctx, deadline_ms);
    JSValue files_val = JS_NewBool(ctx, files_enabled != 0);
    JSValue boot_args[3] = { host_fn, deadline_val, files_val };
    JSValue ctx_obj = JS_Call(ctx, bootstrap_fn, JS_UNDEFINED, 3, boot_args);
    JS_FreeValue(ctx, host_fn);
    JS_FreeValue(ctx, deadline_val);
    JS_FreeValue(ctx, files_val);
    JS_FreeValue(ctx, bootstrap_fn);
    if (JS_IsException(ctx_obj)) {
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }

    const char *req_buf = req_len > 0 ? (const char *)(uintptr_t)req_ptr : "{}";
    size_t req_sz = req_len > 0 ? (size_t)req_len : 2;
    char *req_copy = (char *)malloc(req_sz + 1);
    if (!req_copy) {
        JS_FreeValue(ctx, ctx_obj);
        goto cleanup;
    }
    memcpy(req_copy, req_buf, req_sz);
    req_copy[req_sz] = '\0';
    JSValue req_obj = JS_ParseJSON(ctx, req_copy, req_sz, "<request>");
    free(req_copy);
    if (JS_IsException(req_obj)) {
        JS_FreeValue(ctx, ctx_obj);
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }

    char *code_copy = (char *)malloc((size_t)code_len + 1);
    if (!code_copy) {
        JS_FreeValue(ctx, req_obj);
        JS_FreeValue(ctx, ctx_obj);
        goto cleanup;
    }
    memcpy(code_copy, (const char *)(uintptr_t)code_ptr, (size_t)code_len);
    code_copy[code_len] = '\0';
    JSValue mod_val = JS_Eval(ctx, code_copy, (size_t)code_len, "<plugin>", JS_EVAL_TYPE_MODULE | JS_EVAL_FLAG_COMPILE_ONLY);
    free(code_copy);
    if (JS_IsException(mod_val)) {
        JS_FreeValue(ctx, req_obj);
        JS_FreeValue(ctx, ctx_obj);
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }

    JSModuleDef *mod_def = (JSModuleDef *)JS_VALUE_GET_PTR(mod_val);
    JSValue eval_res = JS_EvalFunction(ctx, mod_val);
    JSValue mod_settled = JS_UNDEFINED;
    if (resolve_result(rt, ctx, eval_res, &mod_settled) < 0) {
        JS_FreeValue(ctx, req_obj);
        JS_FreeValue(ctx, ctx_obj);
        if (falco_should_interrupt() != 0) {
            status = -1;
        } else {
            write_js_exception(ctx, max_output, out_ptr, out_len);
            status = 1;
        }
        goto cleanup;
    }
    JS_FreeValue(ctx, mod_settled);

    JSValue ns = JS_GetModuleNamespace(ctx, mod_def);
    if (JS_IsException(ns)) {
        JS_FreeValue(ctx, req_obj);
        JS_FreeValue(ctx, ctx_obj);
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }

    char *op_name = (char *)malloc((size_t)op_len + 1);
    if (!op_name) {
        JS_FreeValue(ctx, ns);
        JS_FreeValue(ctx, req_obj);
        JS_FreeValue(ctx, ctx_obj);
        goto cleanup;
    }
    memcpy(op_name, (const char *)(uintptr_t)op_ptr, (size_t)op_len);
    op_name[op_len] = '\0';

    JSValue def_export = JS_GetPropertyStr(ctx, ns, "default");
    JSValue op_fn = JS_UNDEFINED;
    JSValue op_this = JS_UNDEFINED;
    if (JS_IsObject(def_export)) {
        op_fn = JS_GetPropertyStr(ctx, def_export, op_name);
        op_this = JS_DupValue(ctx, def_export);
    } else {
        op_fn = JS_GetPropertyStr(ctx, ns, op_name);
        op_this = JS_UNDEFINED;
    }
    free(op_name);
    JS_FreeValue(ctx, def_export);
    JS_FreeValue(ctx, ns);

    if (!JS_IsFunction(ctx, op_fn)) {
        JS_FreeValue(ctx, op_fn);
        JS_FreeValue(ctx, op_this);
        JS_FreeValue(ctx, req_obj);
        JS_FreeValue(ctx, ctx_obj);
        const char *missing = "plugin operation is missing or not a function";
        (void)write_out_bytes(missing, strlen(missing), max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }

    JSValue call_args[2] = { req_obj, ctx_obj };
    JSValue call_ret = JS_Call(ctx, op_fn, op_this, 2, call_args);
    JS_FreeValue(ctx, op_fn);
    JS_FreeValue(ctx, op_this);
    JS_FreeValue(ctx, req_obj);
    JS_FreeValue(ctx, ctx_obj);

    JSValue settled = JS_UNDEFINED;
    if (resolve_result(rt, ctx, call_ret, &settled) < 0) {
        if (falco_should_interrupt() != 0) {
            status = -1;
        } else {
            write_js_exception(ctx, max_output, out_ptr, out_len);
            status = 1;
        }
        goto cleanup;
    }

    JSValue json_val = JS_JSONStringify(ctx, settled, JS_UNDEFINED, JS_UNDEFINED);
    JS_FreeValue(ctx, settled);
    if (JS_IsException(json_val)) {
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }
    if (JS_IsUndefined(json_val)) {
        JS_FreeValue(ctx, json_val);
        const char *undef_msg = "plugin returned undefined";
        (void)write_out_bytes(undef_msg, strlen(undef_msg), max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }
    size_t json_len = 0;
    const char *json_str = JS_ToCStringLen(ctx, &json_len, json_val);
    if (!json_str) {
        JS_FreeValue(ctx, json_val);
        write_js_exception(ctx, max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }
    if (write_out_bytes(json_str, json_len, max_output, out_ptr, out_len) < 0) {
        JS_FreeCString(ctx, json_str);
        JS_FreeValue(ctx, json_val);
        const char *limit_msg = "plugin output exceeds size limit";
        (void)write_out_bytes(limit_msg, strlen(limit_msg), max_output, out_ptr, out_len);
        status = 1;
        goto cleanup;
    }
    JS_FreeCString(ctx, json_str);
    JS_FreeValue(ctx, json_val);
    status = 0;

cleanup:
    JS_FreeContext(ctx);
    JS_FreeRuntime(rt);
    return status;
}
