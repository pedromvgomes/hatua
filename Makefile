# Every operation on this repository: install, build, test, check, release. It is the one place a
# command is spelled, so a developer, CI and a release run the same thing. Workflows install the
# toolchains and call a target; they do not repeat a command.
#
# A target is a thin wrapper over the tool that owns the work (pnpm and turbo for the packages, the
# go tool for the Go modules). Make does not track files, so every target is phony and the tools'
# own caches decide what is redone.
#
#   make help                list the targets
#   make ci                  what a pull request is held to: ci-build, then ci-test
#   make go-check            format, vet and test every Go module
#   make go-check MODULE=source/runner COVERAGE=1
#   make npm-check           build, test, pack and install-check every npm package
#   make npm-check MODULE=source/packages/react RELEASE=1 TARBALL_DIR=/tmp/out
#
# GNU make 4.3 or newer: on macOS, `brew install make` provides `gmake`.

MIN_MAKE := 4.3
ifneq ($(MIN_MAKE),$(firstword $(sort $(MIN_MAKE) $(MAKE_VERSION))))
$(error GNU make $(MIN_MAKE) or newer is required, this is $(MAKE_VERSION); on macOS, `brew install make` and run `gmake`)
endif

# A recipe is one bash script that stops at its first failing command and at a failing stage of a
# pipe, so a recipe reads as the script it is.
SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.ONESHELL:
.SILENT:
.DEFAULT_GOAL := help

# Inputs a caller sets on the command line or in the environment.
#   MODULE          one module of the kind the target takes, by directory: a Go module for the
#                   go-* targets, an npm package for npm-check; every module of that kind when empty
#   COVERAGE        non-empty: the tests write coverage reports
#   COVERAGE_STAGE  a directory to gather the coverage reports into, for CI to upload
#   INSTALL_FLAGS   extra flags for `pnpm install`
#   RELEASE         non-empty: npm-check also refuses a packed manifest still at the unreleased 0.0.0
#   TARBALL_DIR     a directory npm-check copies each checked package's own tarball into, under the
#                   name `pnpm pack` gives it (hatua-react-0.2.0.tgz); nothing is kept when empty
MODULE ?=
COVERAGE ?=
COVERAGE_STAGE ?=
INSTALL_FLAGS ?=
RELEASE ?=
TARBALL_DIR ?=

# Gathering coverage reports the tests did not just write would stage whatever an earlier run left
# on disk, so a stage without COVERAGE is refused.
ifneq ($(COVERAGE_STAGE),)
ifeq ($(COVERAGE),)
$(error COVERAGE_STAGE gathers coverage reports, so it needs COVERAGE=1)
endif
endif

# The Go modules, each built from its own go.mod: toleo releases them as modules of their own.
GO_MODULES := source/sdk/go source/runner source/runner/otel
go_selected := $(if $(MODULE),$(MODULE),$(GO_MODULES))

# The npm packages, each released by toleo as a module of its own.
NPM_MODULES := source/packages/schema source/packages/expressions source/packages/document \
  source/packages/model source/packages/layout source/packages/services source/packages/react \
  source/sdk/js
npm_selected := $(if $(MODULE),$(MODULE),$(NPM_MODULES))

# What `pnpm codegen` writes, relative to source/.
GENERATED := packages/schema/src/generated packages/model/src/generated sdk/go/core.gen.go sdk/go/diagnostics.gen.go sdk/go/timezones.gen.go

.PHONY: help
help: ## List the targets
	awk 'BEGIN { FS = ":.*## " } /^[a-zA-Z0-9_\/%-]+:.*## / { printf "  %-24s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

# ---- aggregates ---------------------------------------------------------------------------------

.PHONY: ci ci-build ci-test
ci: ci-build ci-test ## Everything a pull request is held to

ci-build: lint codegen-check expression-lint typecheck build check-stylesheet storybook ## The build stage of CI

ci-test: test-js $(addprefix npm-check/,$(NPM_MODULES)) go-check go-tidy go-siblings npm-ship expression-drift expression-test $(if $(COVERAGE_STAGE),coverage-collect) ## The test stage of CI

# ---- packages -----------------------------------------------------------------------------------

.PHONY: install lint typecheck build test-js codegen codegen-check check-stylesheet check-coverage-scripts storybook

install: ## Install the packages' dependencies from the lockfile
	cd source
	pnpm install --frozen-lockfile $(INSTALL_FLAGS)

# Formatting and the tier-boundary import rules (primitives may not reach into services, and so
# on): see biome.json overrides.
lint: ## Format and import-boundary check
	cd source
	pnpm biome ci .

typecheck: ## Typecheck every package
	cd source
	pnpm turbo run typecheck

# Every package publishes `files: ["dist"]`, so the whole monorepo is built: a package whose dist/
# is absent publishes an empty tarball.
build: ## Build every package
	cd source
	pnpm turbo run build

# With COVERAGE, `test:coverage` is the only task that runs, and turbo silently skips a package
# that does not declare the task it was asked for. A package carrying `test` but not
# `test:coverage` would never run, and the coverage collection cannot notice, because the other
# packages still produce reports.
check-coverage-scripts:
	cd source
	offenders="$$(find . -name package.json -not -path '*/node_modules/*' \
	  -exec jq -r 'select(.scripts.test != null and .scripts["test:coverage"] == null) | input_filename' {} +)"
	if [ -n "$$offenders" ]; then
	  echo "::error::these declare a test script but no test:coverage, so CI never runs them:"
	  echo "$$offenders"
	  exit 1
	fi

test-js: $(if $(COVERAGE),check-coverage-scripts) ## Test every package
	cd source
	pnpm turbo run $(if $(COVERAGE),test:coverage,test)

codegen: ## Regenerate the generated sources
	cd source
	pnpm codegen

# `git status --porcelain`, not `git diff`: diff ignores untracked files, so a newly generated file
# would pass this check vacuously.
codegen-check: ## Fail when a generated source is stale
	cd source
	pnpm codegen
	changed="$$(git status --porcelain -- $(GENERATED))"
	if [ -n "$$changed" ]; then
	  echo "::error::generated code is stale: run 'make codegen' and commit"
	  echo "$$changed"
	  git diff -- $(GENERATED)
	  exit 1
	fi

# A Host imports nothing: every component renders its own CSS through React 19's
# <style href precedence>, so the published bundle carries that CSS inside the JavaScript and no
# stylesheet beside it. Vite would emit one from the class-map imports; a plugin in
# packages/react/vite.config.ts drops it, and this is what notices if that plugin stops working.
check-stylesheet: build ## Fail when the library ships a stylesheet
	cd source
	if find packages/react/dist -name '*.css' | grep -q .; then
	  echo "::error::packages/react/dist contains a stylesheet; see ADR-0003"
	  find packages/react/dist -name '*.css'
	  exit 1
	fi
	if ! grep -q '@layer hatua' packages/react/dist/index.js; then
	  echo "::error::the base layer is not inlined in dist/index.js; see ADR-0003"
	  exit 1
	fi

# The Storybook only deploys from main, so without this build a pull request could break it and
# nothing would say so until after the merge.
storybook: ## Build the Storybook
	cd source
	pnpm --filter @hatua/react storybook:build

# ---- npm packages -------------------------------------------------------------------------------

.PHONY: npm-check npm-ship

# What a release of one package ships, checked as a consumer receives it. The package is built,
# typechecked and tested together with the @hatua/* packages it depends on (turbo's `<name>...`),
# then packed with them: `pnpm pack` rewrites each `workspace:*` to the exact version in the
# sibling's manifest, so the tarballs are the published form, not the workspace's. The tests run
# the same task test-js does, so in CI the two share turbo's cache rather than running twice.
npm-check: $(addprefix npm-check/,$(npm_selected)) ## Build, test, pack and install-check the npm packages (MODULE=, RELEASE=, TARBALL_DIR=)

# The install runs outside the workspace, from the tarballs alone, so a sibling pinned at a version
# no tarball carries is fetched from the registry instead. The lockfile is what tells the two
# apart: every @hatua/* package in it has to resolve to one of the tarballs, at any depth.
npm-check/%:
	if [ ! -f "$*/package.json" ]; then
	  echo "::error::$* is not an npm package: it has no package.json" >&2
	  exit 2
	fi
	name="$$(jq -r .name "$*/package.json")"
	scratch="$$(mktemp -d)"
	trap 'rm -rf "$$scratch"' EXIT
	mkdir "$$scratch/own" "$$scratch/siblings" "$$scratch/consumer"
	(
	  cd source
	  pnpm turbo run build typecheck $(if $(COVERAGE),test:coverage,test) --filter="$$name..."
	  pnpm --filter "$$name" pack --pack-destination "$$scratch/own" > /dev/null
	  pnpm --filter "$$name^..." pack --pack-destination "$$scratch/siblings" > /dev/null
	)
	own=("$$scratch"/own/*.tgz)
	if [ "$${#own[@]}" -ne 1 ] || [ ! -f "$${own[0]}" ]; then
	  echo "::error::packing $$name did not write exactly one tarball" >&2
	  exit 1
	fi
	tarballs=("$${own[0]}")
	shopt -s nullglob
	tarballs+=("$$scratch"/siblings/*.tgz)
	shopt -u nullglob
	# 0.0.0 is the version every manifest carries between releases, and the registry holds it as a
	# bootstrap, so a release that ships it, or pins a sibling at it, installs and is still wrong.
	if [ -n "$(RELEASE)" ]; then
	  unreleased=0
	  for tarball in "$${tarballs[@]}"; do
	    found="$$(tar -xOzf "$$tarball" package/package.json | jq -r '
	      (select(.version == "0.0.0") | "\(.name) is versioned 0.0.0"),
	      (.name as $$package
	       | (.dependencies // {}) + (.peerDependencies // {}) + (.optionalDependencies // {})
	       | to_entries[]
	       | select((.key | startswith("@hatua/")) and (.value | test("^[~^=]?0\\.0\\.0$$")))
	       | "\($$package) pins \(.key) at \(.value)")')"
	    if [ -n "$$found" ]; then
	      while IFS= read -r line; do echo "::error::$$line, the unreleased version" >&2; done <<< "$$found"
	      unreleased=1
	    fi
	  done
	  if [ "$$unreleased" -ne 0 ]; then
	    echo "a release packs every @hatua/* package at the version its release stamps into the manifest" >&2
	    exit 1
	  fi
	fi
	# A dry run checks the tarball, not the registry: --force skips the registry's refusal of a
	# version it already holds, which is 0.0.0 on every pull request, and a release whose publish
	# succeeded and whose run did not finish is rebuilt the same way.
	npm publish --dry-run --force "$${own[0]}"
	cd "$$scratch/consumer"
	echo '{"name":"consumer","private":true}' > package.json
	npm install --ignore-scripts --no-audit --no-fund "$${tarballs[@]}"
	stray="$$(jq -r '.packages | to_entries[]
	  | select((.key | test("(^|/)node_modules/@hatua/")) and ((.value.resolved // "") | startswith("file:") | not))
	  | "\(.key) from \(.value.resolved // "nowhere")"' package-lock.json)"
	if [ -n "$$stray" ]; then
	  echo "::error::installing $$name resolved @hatua/* packages from somewhere other than its tarballs:" >&2
	  echo "$$stray" >&2
	  exit 1
	fi
	if [ -n "$(TARBALL_DIR)" ]; then
	  mkdir -p "$(abspath $(TARBALL_DIR))"
	  cp "$${own[0]}" "$(abspath $(TARBALL_DIR))/"
	fi
	echo "$$name: $$(basename "$${own[0]}") packs, publishes (dry run) and installs from its tarballs"

# The checks a tarball is held to before toleo-ship.yml publishes it live inline in the workflow,
# whose npm job checks out nothing, so the test reads the step out of the workflow and runs it
# offline, against tarballs it builds and with gh, curl and npm stubbed.
npm-ship: ## Test the npm ship job's publish step offline
	.github/scripts/npm-ship/test/ship_test.sh

# ---- expression toolchain -----------------------------------------------------------------------

.PHONY: expression-lint expression-drift expression-test

# The shared PEG grammar has to stay inside the subset both generators accept.
expression-lint: ## Check the grammar stays in the shared subset
	$(MAKE) -C source/tools/expression lint

# One grammar feeds two generators, and the committed parsers are what every consumer runs. This
# regenerates both, runs the shared scenarios against the fresh output and diffs against what is
# committed, so a stale parser and a failing one are both caught.
expression-drift: ## Fail when a committed parser is stale
	$(MAKE) -C source/tools/expression check-drift

# The same scenario files have to pass in both languages. The two tallies are compared, so a
# scenario one harness counts and the other skips is a failure.
expression-test: ## Run the scenarios in both languages
	$(MAKE) -C source/tools/expression test

# ---- Go modules ---------------------------------------------------------------------------------

.PHONY: go-check go-tidy go-siblings

# The mode comes from the environment: with a go.work above the module it is built in the
# workspace (where the runner resolves hatua.dev/go to the SDK source beside it), and a release exports GOWORK=off and a proxy (`toleo init --release`) so the module
# is built from its own go.mod, as a consumer of the release builds it.
go-check: $(addprefix go-check/,$(go_selected)) ## Format, vet and test the Go modules (MODULE=, COVERAGE=)

# The profile is written inside the module it measures: `go test -coverprofile` is module-scoped,
# and bulwark looks for <moduleDir>/coverage.out.
go-check/%:
	cd $*
	unformatted="$$(gofmt -l .)"
	if [ -n "$$unformatted" ]; then
	  echo "::error::gofmt would reformat these files:"
	  echo "$$unformatted"
	  exit 1
	fi
	go vet ./...
	go test -race $(if $(COVERAGE),-coverprofile=coverage.out) ./...

go-tidy: $(addprefix go-tidy/,$(go_selected)) ## Fail when a go.mod is not tidy on its own

# Against the module's own go.mod and the released siblings' checksums, not the workspace. A release
# pull request moves a module's require to a sibling version that is tagged only once it merges, so
# while the plan names an untagged Go version, those versions are served by the proxy
# `toleo init --release` sets up. That proxy builds them from the working tree, so for a tagged
# version it would contradict go.sum as soon as the module's source moves on.
go-tidy/%:
	pending="$$(git ls-remote --tags --refs origin | sed 's|.*refs/tags/||' | .github/scripts/go-siblings/pending.sh .)"
	if [ -n "$$pending" ]; then
	  eval "$$(env -u GITHUB_ENV toleo init --release --json | jq -r '.data.env | to_entries[] | "export \(.key)=\(.value | @sh)"')"
	fi
	cd $*
	GOWORK=off go mod tidy -diff

# The Go modules depend on their siblings by released version and nothing else: a sibling they
# import is required at one of its tags, nothing is replaced, and each module's tag prefix agrees
# with .toleo.yaml. The offline tests run first, so a broken check cannot pass by accepting
# everything. The tags come from the remote because a checkout carries none.
go-siblings: ## Check how the Go modules depend on each other
	.github/scripts/go-siblings/test/verify_test.sh
	tags="$$(mktemp)"
	trap 'rm -f "$$tags"' EXIT
	git ls-remote --tags --refs origin | sed 's|.*refs/tags/||' > "$$tags"
	.github/scripts/go-siblings/verify.sh . "$$tags"

# ---- coverage -----------------------------------------------------------------------------------

.PHONY: coverage-collect

# Staged under one directory whose contents mirror the repository from its root, rather than
# listing the report paths on an upload directly: several paths make an archive root at their
# common ancestor, which quietly strips the prefix every consumer reads. The tests have to have
# run with COVERAGE first.
coverage-collect: test-js go-check ## Gather the coverage reports into COVERAGE_STAGE
	if [ -z "$(COVERAGE_STAGE)" ]; then
	  echo "COVERAGE_STAGE names the directory to gather into" >&2
	  exit 2
	fi
	collected=0
	while IFS= read -r -d '' report; do
	  mkdir -p "$(COVERAGE_STAGE)/$$(dirname "$$report")"
	  cp "$$report" "$(COVERAGE_STAGE)/$$report"
	  echo "collected $$report"
	  collected=$$((collected + 1))
	done < <(
	  find source \
	    \( -name node_modules -o -name dist -o -name .turbo \) -prune -o \
	    -type f \( -name coverage.out \
	             -o -path '*/coverage/lcov.info' \
	             -o -path '*/coverage/coverage-summary.json' \) -print0
	)
	# An empty artifact is the failure this arrangement exists to avoid: bulwark would find no
	# report, mark every language unmeasured, warn, and still pass.
	if [ "$$collected" -eq 0 ]; then
	  echo "::error::no coverage reports found to upload"
	  exit 1
	fi
	echo "collected $$collected report(s)"
