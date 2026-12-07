#!/usr/bin/env bash
#
# Asserts that the deployed apex still resolves each Go module path.
#
# The Worker's source lives in this repository but its deployed form does not:
# it can be edited in the Cloudflare dashboard, the route can be detached, the
# DNS record can be un-proxied, or the domain can lapse. Any of those leaves
# `go get hatua.dev/go` or `go get hatua.dev/runner` broken with nothing in a
# diff to show for it, so the served bytes are checked against the module path
# each go.mod actually carries.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

go_mods=(
  "$repo_root/source/sdk/go/go.mod"
  "$repo_root/source/runner/go.mod"
)

failed=0

for go_mod in "${go_mods[@]}"; do
  module="$(awk '/^module /{print $2; exit}' "$go_mod")"
  if [[ -z "$module" ]]; then
    echo "no module line in $go_mod" >&2
    failed=1
    continue
  fi

  echo "module path: $module"

  if ! served="$(curl -fsS --max-time 20 "https://${module}?go-get=1" 2>&1)"; then
    echo "https://${module}?go-get=1 did not answer: $served" >&2
    echo >&2
    echo "The script may be deployed but unrouted. A route only fires on a proxied" >&2
    echo "DNS record, and the token needs zone Workers Routes: Edit to attach one." >&2
    failed=1
    continue
  fi

  # The repository the tag names is not asserted here. Whether it is the mirror or
  # something else is a decision recorded in an ADR; what breaks silently is the
  # import path no longer being answered at all.
  if ! grep -qF "content=\"${module} git " <<<"$served"; then
    echo "no go-import tag for ${module} at https://${module}?go-get=1" >&2
    echo "--- served ---" >&2
    echo "$served" >&2
    failed=1
    continue
  fi

  echo "go-import tag present for ${module}"
done

exit "$failed"
