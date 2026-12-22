#!/usr/bin/env bash
# Offline test of verify.sh: each case writes a go.mod of the runner or its
# OpenTelemetry adapter into a throwaway repository beside fixed sibling modules
# and .toleo.yaml, and checks whether the check accepts it.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
verify="$here/../verify.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failures=0

repo="$work/repo"
mkdir -p "$repo/source/sdk/go" "$repo/source/runner/otel"
printf 'module hatua.dev/go\n\ngo 1.27.5\n' > "$repo/source/sdk/go/go.mod"
printf 'module hatua.dev/runner-otel\n\ngo 1.27.5\n' > "$repo/source/runner/otel/go.mod"

toleo_yaml=$'version: 1\nmodules:\n  # the SDK\n  - path: source/sdk/go\n    language: go\n  - path: source/runner\n    tag_prefix: "source/runner"\n    bump_on: [source/sdk/go]\n  - path: source/runner/otel\n'
printf '%s' "$toleo_yaml" > "$repo/.toleo.yaml"

importing=$'package runner\n\nimport _ "hatua.dev/go/schema"\n'
printf '%s' "$importing" > "$repo/source/runner/run.go"

# source/sdk/go/ tags are the SDK's; v0.1.1 is a bare tag verify.sh lists as an SDK
# version, v0.1.2 a bare tag it does not; source/runner/v0.5.0 is the runner's.
default_tags=(source/sdk/go/v0.2.0 source/sdk/go/v0.2.1 v0.1.1 v0.1.2 source/runner/v0.5.0)
printf '%s\n' "${default_tags[@]}" > "$work/tags"

expect() {
  local name="$1" want="$2" got
  if "$verify" "$repo" "$work/tags" >/dev/null 2>&1; then got=accept; else got=refuse; fi
  if [[ "$got" != "$want" ]]; then
    echo "FAIL $name: the check would ${got}, want ${want}"
    failures=$((failures + 1))
  fi
}

# check <name> <accept|refuse> <runner go.mod body after the go directive>
check() {
  printf 'module hatua.dev/runner\n\ngo 1.27.5\n\n%s\n' "$3" > "$repo/source/runner/go.mod"
  expect "$1" "$2"
}

check "a require of an SDK tag is accepted" accept \
  $'require hatua.dev/go v0.2.1'
check "an older SDK tag is accepted" accept \
  $'require hatua.dev/go v0.2.0'
check "a bare tag listed as an SDK version is accepted" accept \
  $'require hatua.dev/go v0.1.1'
check "a bare tag not listed as an SDK version is refused" refuse \
  $'require hatua.dev/go v0.1.2'
check "a version tagged only under another module's prefix is refused" refuse \
  $'require hatua.dev/go v0.5.0'
check "a replace of the sibling by its directory is refused" refuse \
  $'require hatua.dev/go v0.2.1\n\nreplace hatua.dev/go => ../sdk/go'
check "a replace of the sibling by a version is refused" refuse \
  $'require hatua.dev/go v0.2.1\n\nreplace hatua.dev/go => hatua.dev/go v0.2.0'
check "a replace of a non-sibling is refused" refuse \
  $'require hatua.dev/go v0.2.1\n\nreplace gopkg.in/yaml.v3 => ../yaml'
check "an untagged version is refused" refuse \
  $'require hatua.dev/go v0.3.0'
check "a pseudo-version is refused" refuse \
  $'require hatua.dev/go v0.2.2-0.20261201000000-0123456789ab'
check "v0.0.0 is refused once the sibling has a tag" refuse \
  $'require hatua.dev/go v0.0.0'
check "a module that imports the sibling without requiring it is refused" refuse ""

# check_otel <name> <accept|refuse> <adapter go.mod body after the go directive>
check_otel() {
  printf 'module hatua.dev/runner-otel\n\ngo 1.27.5\n\n%s\n' "$3" > "$repo/source/runner/otel/go.mod"
  printf 'module hatua.dev/runner\n\ngo 1.27.5\n\nrequire hatua.dev/go v0.2.1\n' > "$repo/source/runner/go.mod"
  expect "$1" "$2"
}

check_otel "a require of a tag of each sibling is accepted" accept \
  $'require (\n\thatua.dev/go v0.2.0\n\thatua.dev/runner v0.5.0\n)'
check_otel "a runner version tagged only under the SDK's prefix is refused" refuse \
  $'require hatua.dev/runner v0.2.1'
check_otel "a replace of the runner is refused" refuse \
  $'require hatua.dev/runner v0.5.0\n\nreplace hatua.dev/runner => ../'
check_otel "an adapter that requires no sibling and imports none is accepted" accept ""

# The plan of a release pull request, as toleo writes it: a top-level version, then the releases.
plan() {
  mkdir -p "$repo/.toleo"
  printf 'version: 1\nreleases:\n' > "$repo/.toleo/release.yaml"
  while (($# > 0)); do
    printf '  - path: %s\n    module: %s\n    version: %s\n    level: 0\n    reason: changed\n' \
      "$1" "$2" "$3" >> "$repo/.toleo/release.yaml"
    shift 3
  done
}

plan source/sdk/go hatua.dev/go v0.3.0
check "a version the release plan gives the sibling is accepted" accept \
  $'require hatua.dev/go v0.3.0'
plan source/runner hatua.dev/runner v0.3.0
check "a version the plan gives another module is refused" refuse \
  $'require hatua.dev/go v0.3.0'
plan source/sdk/go hatua.dev/go v0.4.0
check "a version the plan does not give the sibling is refused" refuse \
  $'require hatua.dev/go v0.3.0'
rm -r "$repo/.toleo"
check "the same version is refused without a plan" refuse \
  $'require hatua.dev/go v0.3.0'

rm "$repo/source/runner/run.go"
check "a module that imports no sibling and requires none is accepted" accept ""
printf '%s' $'package runner\n\n// see "hatua.dev/go/schema" for the layout\n\n/*\n\t"hatua.dev/go"\n*/\n\nvar path = "hatua.dev/go"\n' > "$repo/source/runner/run.go"
check "a quoted sibling path in a comment or a string is not an import" accept ""
printf '%s' $'package runner\n\nimport (\n\t"hatua.dev/go/schema" /* types */\n)\n' > "$repo/source/runner/run.go"
check "an import followed by a block comment is an import" refuse ""
printf '%s' $'package runner\n\nimport ("hatua.dev/go/schema")\n' > "$repo/source/runner/run.go"
check "a one-line parenthesised import is an import" refuse ""
rm "$repo/source/runner/run.go"
printf '%s' "$importing" > "$repo/source/runner/run.go"

printf 'module hatua.dev/elsewhere\n\ngo 1.27.5\n' > "$repo/source/runner/go.mod"
expect "an unknown module is refused" refuse

body=$'require hatua.dev/go v0.2.1'
printf '%s' "${toleo_yaml/language: go/language: go$'\n'    tag_prefix: sdk}" > "$repo/.toleo.yaml"
check "a tag prefix in .toleo.yaml that is not the table's is refused" refuse "$body"
printf '%s' "${toleo_yaml/source\/runner/source/other}" > "$repo/.toleo.yaml"
check "a module missing from .toleo.yaml is refused" refuse "$body"
rm "$repo/.toleo.yaml"
check "a repository without .toleo.yaml is refused" refuse "$body"
printf '%s' "$toleo_yaml" > "$repo/.toleo.yaml"
check "the shape the check holds to is accepted with .toleo.yaml restored" accept "$body"

printf '%s\n' v0.1.1 > "$work/tags"
check "v0.0.0 is refused once the sibling has a bare tag" refuse \
  $'require hatua.dev/go v0.0.0'

: > "$work/tags"
check "v0.0.0 is accepted while the sibling has no tag" accept \
  $'require hatua.dev/go v0.0.0'

# pending.sh: a planned Go version is pending until it is tagged, and nothing else in the plan is.
expect_pending() {
  local got
  got="$("$here/../pending.sh" "$repo" < "$work/tags")"
  if [[ "$got" != "$2" ]]; then
    echo "FAIL $1: pending.sh printed '${got}', want '$2'"
    failures=$((failures + 1))
  fi
}

: > "$work/tags"
expect_pending "without a plan nothing is pending" ""
plan source/packages/schema @hatua/schema v0.3.0 source/sdk/go hatua.dev/go v0.3.0
expect_pending "an untagged Go version is pending" "source/sdk/go/v0.3.0"
echo source/sdk/go/v0.3.0 > "$work/tags"
expect_pending "a tagged Go version is not pending" ""

((failures == 0)) && echo "verify_test: ok"
exit "$failures"
