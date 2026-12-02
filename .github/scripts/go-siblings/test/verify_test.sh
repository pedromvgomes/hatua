#!/usr/bin/env bash
# Offline test of verify.sh: each case writes the runner's go.mod into a
# throwaway repository beside a fixed SDK module, and checks whether the
# check accepts it.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
verify="$here/../verify.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failures=0

mkdir -p "$work/repo/source/sdk/go" "$work/repo/source/runner"
printf 'module hatua.dev/go\n\ngo 1.26.0\n' > "$work/repo/source/sdk/go/go.mod"
printf '%s\n' v0.1.0 v0.1.1 > "$work/tags"

# check <name> <accept|refuse> <runner go.mod body after the go directive>
check() {
  local name="$1" want="$2" body="$3" got
  printf 'module hatua.dev/runner\n\ngo 1.26.0\n\n%s\n' "$body" > "$work/repo/source/runner/go.mod"
  if "$verify" "$work/repo" "$work/tags" >/dev/null 2>&1; then got=accept; else got=refuse; fi
  if [[ "$got" != "$want" ]]; then
    echo "FAIL $name: the check would ${got}, want ${want}"
    failures=$((failures + 1))
  fi
}

check "a tagged require with a directory replace is accepted" accept \
  $'require hatua.dev/go v0.1.1\n\nreplace hatua.dev/go => ../sdk/go'
check "an older tag is accepted" accept \
  $'require hatua.dev/go v0.1.0\n\nreplace hatua.dev/go => ../sdk/go'
check "a require without a replace is refused" refuse \
  $'require hatua.dev/go v0.1.1'
check "an untagged version is refused" refuse \
  $'require hatua.dev/go v0.2.0\n\nreplace hatua.dev/go => ../sdk/go'
check "a pseudo-version is refused" refuse \
  $'require hatua.dev/go v0.1.2-0.20261201000000-0123456789ab\n\nreplace hatua.dev/go => ../sdk/go'
check "v0.0.0 is refused once the sibling has a tag" refuse \
  $'require hatua.dev/go v0.0.0\n\nreplace hatua.dev/go => ../sdk/go'
check "a replace naming a version on the left is refused" refuse \
  $'require hatua.dev/go v0.1.1\n\nreplace hatua.dev/go v0.1.1 => ../sdk/go'
check "a replace naming a version on the right is refused" refuse \
  $'require hatua.dev/go v0.1.1\n\nreplace hatua.dev/go => hatua.dev/go v0.1.0'
check "a replace by another directory is refused" refuse \
  $'require hatua.dev/go v0.1.1\n\nreplace hatua.dev/go => ../sdk'
check "a replace of a non-sibling is refused" refuse \
  $'require hatua.dev/go v0.1.1\n\nreplace (\n\thatua.dev/go => ../sdk/go\n\tgopkg.in/yaml.v3 => ../yaml\n)'
check "a module with no sibling is accepted" accept ""

printf 'module hatua.dev/elsewhere\n\ngo 1.26.0\n' > "$work/repo/source/runner/go.mod"
if "$verify" "$work/repo" "$work/tags" >/dev/null 2>&1; then
  echo "FAIL an unknown module: the check would accept, want refuse"
  failures=$((failures + 1))
fi

: > "$work/tags"
check "v0.0.0 is accepted while the sibling has no tag" accept \
  $'require hatua.dev/go v0.0.0\n\nreplace hatua.dev/go => ../sdk/go'

((failures == 0)) && echo "verify_test: ok"
exit "$failures"
