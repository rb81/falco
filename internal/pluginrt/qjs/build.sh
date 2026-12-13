#!/usr/bin/env bash
set -euo pipefail

# Rebuilds the restricted QuickJS-ng WASI reactor binary from the vendored C sources.
dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

clang --target=wasm32-wasi --sysroot=/usr/wasm32-wasi \
  -O2 -D_GNU_SOURCE -DQUICKJS_NG_BUILD \
  -D_WASI_EMULATED_PROCESS_CLOCKS -D_WASI_EMULATED_SIGNAL \
  -I"${dir}" \
  -Wl,--no-entry -Wl,-z,stack-size=1048576 -mexec-model=reactor -nodefaultlibs \
  "${dir}/falco_reactor.c" \
  "${dir}/dtoa.c" \
  "${dir}/libregexp.c" \
  "${dir}/libunicode.c" \
  "${dir}/quickjs.c" \
  -lc -lm -lwasi-emulated-process-clocks -lwasi-emulated-signal \
  -o "${dir}/reactor.wasm"
