#!/usr/bin/env bash
# verify.sh — checks how each Go module in this repository depends on the others.
#
# usage: verify.sh <repo-root> <tags-file>
#
#   repo-root  the repository's root directory
#   tags-file  every tag of the repository, one per line, without refs/tags/
#
# A module that requires a sibling develops against the sibling's source beside
# it (ADR-0033). So for each sibling it requires, its go.mod carries:
#
#   require <sibling> <a released version of the sibling>
#   replace <sibling> => <relative path to the sibling's directory>
#
# and the check fails:
#
#   - a sibling required without a `replace`, or replaced by any other directory
#   - a `replace` that names a version on either side
#   - a sibling required at a version that is not one of its tags — a
#     pseudo-version included. `v0.0.0` is accepted only while the sibling has
#     never been released.
#   - a `replace` of a module that is not a sibling the go.mod requires
#   - a go.mod whose module is not in the table below, or not in its directory
#
# A tagged go.mod is never checked here: a release drops the `replace` on a
# release commit, which is the only place one is dropped.
set -euo pipefail

root="$(cd "${1:?repository root}" && pwd -P)"
tags_file="${2:?tags file}"

# module path, directory under the root, and the prefix its tags put before
# the version (`-` for none): the SDK is tagged v1.2.3, the runner runner/v1.2.3
siblings=(
  "hatua.dev/go source/sdk/go -"
  "hatua.dev/runner source/runner runner/"
)

dir_of() {
  local entry
  for entry in "${siblings[@]}"; do
    read -r m d _ <<<"$entry"
    [[ "$m" == "$1" ]] && { echo "$d"; return 0; }
  done
  return 1
}

prefix_of() {
  local entry
  for entry in "${siblings[@]}"; do
    read -r m _ p <<<"$entry"
    [[ "$m" == "$1" ]] && { [[ "$p" == - ]] && echo "" || echo "$p"; return 0; }
  done
  return 1
}

failures=0
fail() {
  echo "::error file=$1::$2"
  failures=$((failures + 1))
}

mapfile -t gomods < <(
  cd "$root" && find source -name go.mod -not -path '*/node_modules/*' | sort
)

if ((${#gomods[@]} == 0)); then
  echo "::error::no go.mod was found under ${root}/source"
  exit 1
fi

for gomod in "${gomods[@]}"; do
  dir="$(dirname "$gomod")"
  json="$(cd "$root/$dir" && GOWORK=off go mod edit -json)"
  module="$(jq -r '.Module.Path' <<<"$json")"

  if ! want_dir="$(dir_of "$module")"; then
    fail "$gomod" "${module} is not a module this check knows; add it to the table in verify.sh"
    continue
  fi
  if [[ "$want_dir" != "$dir" ]]; then
    fail "$gomod" "${module} belongs in ${want_dir}, not ${dir}"
    continue
  fi

  required=()
  while IFS=$'\t' read -r path version; do
    [[ -n "$path" ]] || continue
    sibling_dir="$(dir_of "$path")" || continue
    required+=("$path")
    prefix="$(prefix_of "$path")"

    if [[ "$version" =~ -[0-9]{14}-[0-9a-f]{12}$ ]]; then
      fail "$gomod" "${path} is required at the pseudo-version ${version}; require one of its tags"
    elif grep -qxF -- "${prefix}${version}" "$tags_file"; then
      :
    elif [[ "$version" == v0.0.0 ]] && ! grep -q -- "^${prefix}v[0-9]" "$tags_file"; then
      :
    else
      fail "$gomod" "${path} is required at ${version}, and ${prefix}${version} is not a tag"
    fi

    replace="$(jq -c --arg p "$path" '[.Replace[]? | select(.Old.Path == $p)] | first // empty' <<<"$json")"
    if [[ -z "$replace" ]]; then
      fail "$gomod" "${path} is required without a replace; develop against it with: replace ${path} => <path to ${sibling_dir}>"
      continue
    fi
    old_version="$(jq -r '.Old.Version // ""' <<<"$replace")"
    new_path="$(jq -r '.New.Path' <<<"$replace")"
    new_version="$(jq -r '.New.Version // ""' <<<"$replace")"
    if [[ -n "$old_version" || -n "$new_version" ]]; then
      fail "$gomod" "the replace of ${path} names a version; it replaces every version with a directory"
      continue
    fi
    target="$(cd "$root/$dir" && cd "$new_path" 2>/dev/null && pwd -P)" || target=""
    if [[ "$target" != "$root/$sibling_dir" ]]; then
      fail "$gomod" "${path} is replaced by ${new_path}, which is not ${sibling_dir}"
    fi
  done < <(jq -r '.Require[]? | [.Path, .Version] | @tsv' <<<"$json")

  while IFS= read -r old; do
    [[ -n "$old" ]] || continue
    found=""
    for r in "${required[@]}"; do [[ "$r" == "$old" ]] && found=yes; done
    [[ -n "$found" ]] || fail "$gomod" "${old} is replaced, and it is not a sibling this module requires"
  done < <(jq -r '.Replace[]?.Old.Path' <<<"$json")
done

if ((failures > 0)); then
  exit 1
fi
echo "go siblings: ${#gomods[@]} module(s) ok"
