#!/usr/bin/env bash
# Fails if the harness binary is not statically linked.
# A dynamic binary has a .dynamic section / INTERP header and could dlopen;
# a static one cannot load libraries at all — this is the definitive gate.
set -euo pipefail

BIN="${1:?usage: static_check.sh <binary>}"

# 1. No ELF interpreter (dynamic binaries have PT_INTERP pointing at ld-linux)
if readelf -l "$BIN" 2>/dev/null | grep -q "INTERP"; then
    echo "FAIL: $BIN has an ELF interpreter (dynamically linked)" >&2
    exit 1
fi

# 2. No .dynamic section
if readelf -d "$BIN" 2>/dev/null | grep -qE "Shared library|NEEDED"; then
    echo "FAIL: $BIN has dynamic dependencies" >&2
    exit 1
fi

# 3. file(1) confirmation
if ! file -b "$BIN" | grep -q "statically linked"; then
    echo "FAIL: $BIN is not reported as statically linked: $(file -b "$BIN")" >&2
    exit 1
fi

echo "PASS: $BIN is statically linked (cannot load dynamic libraries)"