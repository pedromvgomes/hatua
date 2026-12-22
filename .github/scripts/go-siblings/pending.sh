#!/usr/bin/env bash
# pending.sh — prints the tag of every Go module version .toleo/release.yaml plans that is not yet
# tagged.
#
# usage: pending.sh <repo-root>, with every tag of the repository on stdin, one per line
#
# The plan stays on main after its release, so its presence alone does not say a release is open.
# A Go module's tag is `<path>/<version>`; an entry whose path holds no go.mod is not a Go module.
set -euo pipefail

root="${1:?repository root}"
plan="$root/.toleo/release.yaml"
tags="$(cat)"
[[ -f "$plan" ]] || exit 0

while read -r path version; do
  [[ -f "$root/$path/go.mod" ]] || continue
  [[ $'\n'"$tags"$'\n' == *$'\n'"$path/$version"$'\n'* ]] || echo "$path/$version"
done < <(awk '/^  - path:/ { path = $3 } /^    version:/ { print path, $2 }' "$plan")
