#!/usr/bin/env bash
# verify.sh — checks how each Go module in this repository depends on the others.
#
# usage: verify.sh <repo-root> <tags-file>
#
#   repo-root  the repository's root directory
#   tags-file  every tag of the repository, one per line, without refs/tags/
#
# A module that imports a sibling requires a released version of it, and its
# go.mod names nothing else about the sibling:
#
#   require <sibling> <a released version of the sibling>
#
# It develops against the sibling's source through the root go.work, which
# never reaches a release: toleo builds each module from its own go.mod. So the
# check fails:
#
#   - a module that imports a sibling and does not require it
#   - a sibling required at a version that is not one of its tags — a
#     pseudo-version included — or a version in .toleo/release.yaml, which a
#     release pull request names before it is tagged. `v0.0.0` is accepted only
#     while the sibling has never been released.
#   - any `replace`: a replace of a sibling pins the module to a directory its
#     release does not have, and no other module is replaced here either
#   - a go.mod whose module is not in the table below, or not in its directory
#   - a module whose tag_prefix in .toleo.yaml is declared as anything but the table's
set -euo pipefail

root="$(cd "${1:?repository root}" && pwd -P)"
tags_file="${2:?tags file}"

# module path, directory under the root, and the prefix toleo tags its versions
# with. go-vanity serves each module from its directory, and the go command reads a
# subdirectory module's versions from tags named <directory>/vX.Y.Z, so the prefix is the
# directory: hatua.dev/go v1.2.3 is the tag source/sdk/go/v1.2.3. A module's tag_prefix in
# .toleo.yaml is left to default to its path.
siblings=(
  "hatua.dev/go source/sdk/go source/sdk/go"
  "hatua.dev/runner source/runner source/runner"
  "hatua.dev/runner-otel source/runner/otel source/runner/otel"
)

# Versions of a sibling tagged without its prefix. hatua.dev/go v0.1.0 and
# v0.1.1 are the repository-wide tags v0.1.0 and v0.1.1, released together
# with the npm packages; every other bare v* tag is an npm release and no
# version of any Go module.
bare_versions=(
  "hatua.dev/go v0.1.0"
  "hatua.dev/go v0.1.1"
)

dir_of() {
  local entry m d
  for entry in "${siblings[@]}"; do
    read -r m d _ <<<"$entry"
    [[ "$m" == "$1" ]] && { echo "$d"; return 0; }
  done
  return 1
}

prefix_of() {
  local entry m p
  for entry in "${siblings[@]}"; do
    read -r m _ p <<<"$entry"
    [[ "$m" == "$1" ]] && { echo "$p"; return 0; }
  done
  return 1
}

# Whether <tag> is a tag of the repository, or a tag the release plan names. The release pull
# request moves a module's require to the version the plan gives its dependency, which is tagged
# only once that pull request merges.
has_tag() {
  grep -qxF -- "$1" "$tags_file" || grep -qxF -- "$1" <<<"$planned_tags"
}

# Whether <module> <version> is listed in bare_versions and tagged.
is_bare_release() {
  local entry m v
  for entry in "${bare_versions[@]}"; do
    read -r m v <<<"$entry"
    [[ "$m" == "$1" && "$v" == "$2" ]] && has_tag "$v" && return 0
  done
  return 1
}

# Whether <module> has any released version at all.
has_release() {
  local entry m v
  grep -q -- "^$(prefix_of "$1")/v[0-9]" "$tags_file" && return 0
  for entry in "${bare_versions[@]}"; do
    read -r m v <<<"$entry"
    [[ "$m" == "$1" ]] && has_tag "$v" && return 0
  done
  return 1
}

# Prints `<prefix>/<version>` for each release of .toleo/release.yaml, the plan of an open release
# pull request. Only the keys of an entry count, so the plan's own `version:` at the top level is
# not read as a release.
planned_tags_of() {
  local plan="$root/.toleo/release.yaml" module version prefix
  [[ -f "$plan" ]] || return 0
  while IFS=$'\t' read -r module version; do
    prefix="$(prefix_of "$module")" || continue
    echo "${prefix}/${version}"
  done < <(awk '
    function flush() { if (module != "" && version != "") print module "\t" version; module = ""; version = "" }
    /^  - / { flush() }
    /^    module:/ { module = $2 }
    /^    version:/ { version = $2 }
    END { flush() }
  ' "$plan")
}

# Prints `<path>\t<tag_prefix>` for each entry of .toleo.yaml's `modules:`
# list, `-` when it names no prefix. A key counts only at the entry's own
# level, so a nested map that happens to carry `path:` is not read as one.
toleo_prefixes() {
  awk -v q="'" '
    function flush() {
      if (path != "") print path "\t" (prefix == "" ? "-" : prefix)
      path = ""; prefix = ""
    }
    function value(s) {
      sub(/^[^:]*:[[:space:]]*/, "", s)
      gsub(/^"|"$/, "", s)
      gsub("^" q "|" q "$", "", s)
      return s
    }
    /^[[:space:]]*(#|$)/ { next }
    { sub(/[[:space:]]+#.*$/, "") }
    /^[^[:space:]]/ { flush(); in_modules = ($0 ~ /^modules:/); item = -1; next }
    !in_modules { next }
    {
      line = $0
      match(line, /^[[:space:]]*/); indent = RLENGTH
      if (substr(line, indent + 1, 2) == "- " && (item < 0 || indent == item)) {
        flush(); item = indent
        line = substr(line, indent + 3)
      } else if (indent == item + 2) {
        line = substr(line, indent + 1)
      } else {
        next
      }
      if (line ~ /^path:/) path = value(line)
      else if (line ~ /^tag_prefix:/) prefix = value(line)
    }
    END { flush() }
  ' "$1"
}

failures=0
fail() {
  echo "::error file=$1::$2"
  failures=$((failures + 1))
}

planned_tags="$(planned_tags_of)"

toleo="$root/.toleo.yaml"
if [[ ! -f "$toleo" ]]; then
  fail ".toleo.yaml" "${toleo} does not exist; toleo names the tag prefix of every module"
else
  toleo_table="$(toleo_prefixes "$toleo")"
  for entry in "${siblings[@]}"; do
    read -r m d p <<<"$entry"
    declared="$(awk -F '\t' -v d="$d" '$1 == d { print $2; exit }' <<<"$toleo_table")"
    if [[ -z "$declared" ]]; then
      fail ".toleo.yaml" "${d} is not a module in .toleo.yaml"
    elif [[ "$declared" != "-" && "$declared" != "$p" ]]; then
      fail ".toleo.yaml" "${d} has tag_prefix ${declared} in .toleo.yaml, and the go command reads ${m} from tags named ${p}/"
    fi
  done
fi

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

  # What the module's packages and tests import, as the go command parses it, so a quoted path in
  # a comment or a string literal is not an import and every import form is one. The go command
  # skips testdata/, which it never builds, and -e lists a package whose imports do not resolve,
  # which is the case being looked for. The module cache is not consulted and go.mod is not
  # rewritten. Files behind a build constraint this host does not satisfy are not listed, so a
  # sibling imported only from one is not seen here. The `GOWORK=off go mod tidy -diff` of
  # `make go-tidy`, which counts every tag, catches it.
  imported="$(cd "$root/$dir" \
    && GOWORK=off GOPROXY=off GOFLAGS=-mod=readonly \
      go list -e -test -f '{{join .Imports "\n"}}{{"\n"}}{{join .TestImports "\n"}}{{"\n"}}{{join .XTestImports "\n"}}' ./...)" \
    || { fail "$gomod" "go list could not read the imports of ${module}"; continue; }

  for entry in "${siblings[@]}"; do
    read -r sibling _ _ <<<"$entry"
    [[ "$sibling" != "$module" ]] || continue
    if grep -qxE -- "${sibling//./\\.}(/.*)?" <<<"$imported" \
      && ! jq -e --arg p "$sibling" '.Require[]? | select(.Path == $p)' <<<"$json" >/dev/null; then
      fail "$gomod" "${module} imports ${sibling} and does not require it; require one of its released versions"
    fi
  done

  while IFS=$'\t' read -r path version; do
    [[ -n "$path" ]] || continue
    dir_of "$path" >/dev/null || continue
    prefix="$(prefix_of "$path")"

    if [[ "$version" =~ -[0-9]{14}-[0-9a-f]{12}$ ]]; then
      fail "$gomod" "${path} is required at the pseudo-version ${version}; require one of its tags"
    elif has_tag "${prefix}/${version}" || is_bare_release "$path" "$version"; then
      :
    elif [[ "$version" == v0.0.0 ]] && ! has_release "$path"; then
      :
    else
      fail "$gomod" "${path} is required at ${version}, and ${prefix}/${version} is neither a tag nor a version of the release plan"
    fi
  done < <(jq -r '.Require[]? | [.Path, .Version] | @tsv' <<<"$json")

  while IFS= read -r old; do
    [[ -n "$old" ]] || continue
    if sibling_dir="$(dir_of "$old")"; then
      fail "$gomod" "${old} is replaced; the root go.work builds against ${sibling_dir}, and a go.mod names only a released version"
    else
      fail "$gomod" "${old} is replaced; a go.mod in this repository replaces no module"
    fi
  done < <(jq -r '.Replace[]?.Old.Path' <<<"$json")
done

if ((failures > 0)); then
  exit 1
fi
echo "go siblings: ${#gomods[@]} module(s) ok"
