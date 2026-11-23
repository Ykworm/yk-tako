#!/bin/bash
# Reproducible build of the tako patched QuickJS-WASM variant
# (@jitl/quickjs-wasmfile-release-sync + host promise rejection tracker).
#
# Sources and versions (all pinned):
#   quickjs-emscripten  v0.32.0   https://github.com/justjake/quickjs-emscripten
#                                 commit df4efb9ef2cb25c417ecb57986da462d11b244ed
#   vendored quickjs    2025-09-13+f1139494 (inside the above repo, vendor/quickjs)
#   emscripten          5.0.1     (same version the upstream Makefile pins)
#   node                22.23.2   (runtime; only needed to verify, not to build)
#
# Patch: ./interface.c.patch (single file, applied to c/interface.c):
#   - installs QuickJS's JS_SetHostPromiseRejectionTracker on every runtime
#     created by QTS_NewRuntime (always-on, see REPRODUCE.md);
#   - forwards ONLY the is_handled flag to the host via an EM_JS trampoline
#     reading globalThis['takoRejectionCount'] (quoted key: survives --closure).
#   No new exported wasm symbols are added; the published ffi.mjs/index.mjs
#   wrappers work unchanged.
#
# Usage:  ./build.sh <quickjs-emscripten-checkout> <output-dist-dir>
# The checkout must be at commit df4efb9e... with vendor/quickjs present.
# Verifying the output: see flow-runner/vendor/quickjs-patch/REPRODUCE.md.
set -euo pipefail

SRC_DIR="${1:?usage: build.sh <quickjs-emscripten-checkout> <output-dist-dir>}"
OUT_DIR="${2:?usage: build.sh <quickjs-emscripten-checkout> <output-dist-dir>}"
HERE="$(cd "$(dirname "$0")" && pwd)"

command -v emcc >/dev/null || { echo "emcc not in PATH (need emscripten 5.0.1: ./emsdk install 5.0.1 && ./emsdk activate 5.0.1)" >&2; exit 1; }
emcc --version | head -1 | grep -q "5.0.1" || { echo "emcc is not 5.0.1; upstream pins 5.0.1" >&2; exit 1; }

cd "$SRC_DIR"
git rev-parse HEAD | grep -q df4efb9ef2cb25c417ecb57986da462d11b244ed || { echo "checkout is not quickjs-emscripten v0.32.0 (df4efb9e)" >&2; exit 1; }
git diff --quiet c/interface.c || { echo "c/interface.c already modified; start from a clean checkout" >&2; exit 1; }
git apply "$HERE/interface.c.patch"

BUILD="$(mktemp -d)"
trap 'rm -rf "$BUILD"' EXIT
mkdir -p "$BUILD/wrapper" "$BUILD/quickjs"

# symbols list: same regex as upstream scripts/generate.ts buildSymbols, i.e.
# every QTS_* function definition in c/interface.c, plus _malloc and _free.
python3 - "$BUILD/wrapper/symbols.json" <<'PY'
import re, json, sys
src = open('c/interface.c').read()
DECL_RE = re.compile(r'^([\w()* ]+[\s*]+)(QTS_\w+)(\((.*?)\)) ?{$', re.M)
names = ["_" + m.group(2) for m in DECL_RE.finditer(src)]
json.dump(names + ["_malloc", "_free"], open(sys.argv[1], 'w'))
PY

CFLAGS="-s MODULARIZE=1 -s IMPORTED_MEMORY=1 -s EXPORT_NAME=QuickJSRaw -s INVOKE_RUN=0 \
 -s ALLOW_MEMORY_GROWTH=1 -s ALLOW_TABLE_GROWTH=1 -s STACK_SIZE=5MB \
 -s IGNORE_MISSING_MAIN=0 --no-entry -s AUTO_JS_LIBRARIES=0 -s -lccall.js \
 -s AUTO_NATIVE_LIBRARIES=0 -s AUTO_ARCHIVE_INDEXES=0 -s DEFAULT_TO_CXX=0 \
 -s ALLOW_UNIMPLEMENTED_SYSCALLS=0 -s MIN_NODE_VERSION=160000 -s NODEJS_CATCH_EXIT=0 \
 -s EXPORTED_RUNTIME_METHODS=@exportedRuntimeMethods.json \
 -Oz -flto --closure 1 -s FILESYSTEM=0 \
 --pre-js templates/pre-extension.js --pre-js templates/pre-wasmMemory.js \
 -s EXPORT_ES6=1 -s ENVIRONMENT=node"
QDEF='-D_GNU_SOURCE -DCONFIG_VERSION="2025-09-13" -DCONFIG_STACK_CHECK'

for f in quickjs dtoa libregexp libunicode cutils quickjs-libc; do
  emcc $CFLAGS $QDEF -c -o "$BUILD/quickjs/$f.o" "vendor/quickjs/$f.c"
done
emcc $CFLAGS -Wcast-function-type -c -o "$BUILD/wrapper/interface.o" c/interface.c
emcc $CFLAGS -Wcast-function-type \
  -s EXPORTED_FUNCTIONS=@"$BUILD/wrapper/symbols.json" \
  -o "$OUT_DIR/emscripten-module.mjs" \
  "$BUILD/wrapper/interface.o" "$BUILD"/quickjs/*.o

# Restore the pristine wrapper so the checkout stays clean.
git checkout -- c/interface.c
echo "built: $OUT_DIR/emscripten-module.mjs + $OUT_DIR/emscripten-module.wasm"
