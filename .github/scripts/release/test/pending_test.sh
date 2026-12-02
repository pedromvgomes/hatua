#!/usr/bin/env bash
# Offline test of pending.sh: each case builds a notes directory and the three
# tag lists, and compares what a sweep names with what it should.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
pending="$here/../pending.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failures=0

# Lists are space-separated; each name in <notes> becomes an empty file.
setup() {
  local notes="$1" tags="$2" bot="$3" releases="$4"
  rm -rf "$work/notes"
  mkdir -p "$work/notes"
  for n in $notes; do
    mkdir -p "$(dirname "$work/notes/$n")"
    : > "$work/notes/$n"
  done
  tr ' ' '\n' <<<"$tags" > "$work/tags"
  tr ' ' '\n' <<<"$bot" > "$work/bot"
  tr ' ' '\n' <<<"$releases" > "$work/releases"
}

# check <name> <notes> <tags> <bot-tags> <releases> <expected json>
check() {
  local name="$1" want="$6" got
  setup "$2" "$3" "$4" "$5"
  got="$("$pending" "$work/notes" "$work/tags" "$work/bot" "$work/releases")"
  if [[ "$got" != "$want" ]]; then
    echo "FAIL $name: got $got, want $want"
    failures=$((failures + 1))
  fi
}

check "nothing pending" \
  "v0.1.0.md" "v0.1.0" "v0.1.0" "v0.1.0" \
  '{"release":null,"finish":[]}'
check "notes without a tag are released" \
  "v0.1.0.md v0.2.0.md" "v0.1.0" "" "v0.1.0" \
  '{"release":"v0.2.0","finish":[]}'
check "a workflow tag with notes and no release is finished" \
  "v0.1.0.md" "v0.1.0" "v0.1.0" "" \
  '{"release":null,"finish":["v0.1.0"]}'
check "a hand-made tag with notes and no release is not finished" \
  "v0.1.0.md v0.1.1.md" "v0.1.0 v0.1.1" "" "v0.1.1" \
  '{"release":null,"finish":[]}'
check "a tag without notes is never finished" \
  "" "v0.1.0" "v0.1.0" "" \
  '{"release":null,"finish":[]}'
check "a notes file that is not a version is ignored" \
  "README.md v1.md notes.md" "" "" "" \
  '{"release":null,"finish":[]}'
check "notes in a subdirectory belong to another stream" \
  "runner/v0.1.0.md" "" "" "" \
  '{"release":null,"finish":[]}'
check "a pre-release version is released" \
  "v0.2.0-rc.1.md" "" "" "" \
  '{"release":"v0.2.0-rc.1","finish":[]}'
check "a release and a finish are named together" \
  "v0.1.0.md v0.2.0.md" "v0.1.0" "v0.1.0" "" \
  '{"release":"v0.2.0","finish":["v0.1.0"]}'
check "an empty directory releases nothing" \
  "" "" "" "" \
  '{"release":null,"finish":[]}'

setup "v0.1.0.md v0.2.0.md" "" "" ""
if "$pending" "$work/notes" "$work/tags" "$work/bot" "$work/releases" >/dev/null 2>&1; then
  echo "FAIL two pending versions: pending.sh succeeded"
  failures=$((failures + 1))
fi

((failures == 0)) && echo "pending_test: ok"
exit "$failures"
