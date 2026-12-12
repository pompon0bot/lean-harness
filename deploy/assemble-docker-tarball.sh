#!/usr/bin/env bash
# Assemble a docker-load tarball from a rules_oci tarball.spec (mtree format).
# Usage: assemble-docker-tarball.sh <tarball.spec> <output.tar>
#
# rules_oci's oci_load generates an mtree spec (path -> content mapping) but
# leaves the final tar to the consumer (bsdtar's mtree support varies). This
# script stages the spec's entries and tars them into docker-load format.
set -euo pipefail

SPEC="${1:?usage: assemble-docker-tarball.sh <tarball.spec> <output.tar>}"
OUT="${2:?usage: assemble-docker-tarball.sh <tarball.spec> <output.tar>}"

STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT

# Parse mtree spec: "<tar_path> ... content=<src>"
while IFS= read -r line; do
    [ -z "$line" ] && continue
    tar_path=$(echo "$line" | awk '{print $1}')
    src=$(echo "$line" | grep -oE 'content=[^ ]+' | head -1 | cut -d= -f2-)
    [ -z "$src" ] && continue
    dst="$STAGE/$tar_path"
    mkdir -p "$(dirname "$dst")"
    real=$(readlink -f "$src")
    if [ -d "$real" ]; then
        cp -r "$real" "$dst"
    else
        cp -L "$real" "$dst"
    fi
done < "$SPEC"

tar -cf "$OUT" -C "$STAGE" .
echo "assembled $OUT ($(du -h "$OUT" | cut -f1))"