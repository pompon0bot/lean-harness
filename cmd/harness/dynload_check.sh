#!/usr/bin/env bash
# Runtime gate: run the binary under strace and fail if it opens/mmaps
# any shared library (.so). Catches dlopen-style loads in case a future
# change reintroduces dynamic linking (belt-and-suspenders with static_check).
set -euo pipefail

BIN="${1:?usage: dynload_check.sh <binary> [args...]}"
shift

STRACE_LOG=$(mktemp)
trap 'rm -f "$STRACE_LOG"' EXIT

strace -f -e trace=openat,open,mmap -o "$STRACE_LOG" "$BIN" "$@" >/dev/null 2>&1 || true

if grep -qE '"[^"]*\.so(\.[0-9]+)*"' "$STRACE_LOG"; then
    echo "FAIL: $BIN loaded a shared library:" >&2
    grep -oE '"[^"]*\.so(\.[0-9]+)*"' "$STRACE_LOG" | sort -u >&2
    exit 1
fi

echo "PASS: $BIN loaded no shared libraries at runtime"