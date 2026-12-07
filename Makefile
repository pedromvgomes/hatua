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
#   MODULE          one Go module, by directory; every Go module when empty
#   COVERAGE        non-empty: the tests write coverage reports
#   COVERAGE_STAGE  a directory to gather the coverage reports into, for CI to upload
#   INSTALL_FLAGS   extra flags for `pnpm install`
MODULE ?=
COVERAGE ?=
COVERAGE_STAGE ?=
INSTALL_FLAGS ?=

# Gathering coverage reports the tests did not just write would stage whatever an earlier run left
# on disk, so a stage without COVERAGE is refused.
ifneq ($(COVERAGE_STAGE),)
ifeq ($(COVERAGE),)
$(error COVERAGE_STAGE gathers coverage reports, so it needs COVERAGE=1)
endif
endif

# The Go modules, each built from its own go.mod: toleo releases them as modules of their own.
GO_MODULES := source/sdk/go source/runner
go_selected := $(if $(MODULE),$(MODULE),$(GO_MODULES))

# What `pnpm codegen` writes, relative to source/.
GENERATED := packages/schema/src/generated packages/model/src/generated sdk/go/core.gen.go sdk/go/diagnostics.gen.go

.PHONY: help
help: ## List the targets
	awk 'BEGIN { FS = ":.*## " } /^[a-zA-Z0-9_\/%-]+:.*## / { printf "  %-24s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

# ---- aggregates ---------------------------------------------------------------------------------

.PHONY: ci ci-build ci-test
ci: ci-build ci-test ## Everything a pull request is held to

ci-build: lint codegen-check expression-lint typecheck build check-stylesheet storybook ## The build stage of CI

ci-test: test-js go-check go-tidy go-siblings release-plan-test expression-drift expression-test $(if $(COVERAGE_STAGE),coverage-collect) ## The test stage of CI

# ---- packages -----------------------------------------------------------------------------------

.PHONY: install lint typecheck build test-js codegen codegen-check check-stylesheet check-coverage-scripts storybook apex-deploy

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

apex-deploy: ## Deploy the apex Worker
	cd source
	pnpm --filter @hatua/apex run deploy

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

.PHONY: go-check go-tidy go-siblings release-plan-test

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
# while the release plan is present the versions it names are served by the proxy
# `toleo init --release` sets up.
go-tidy/%:
	if [ -f .toleo/release.yaml ]; then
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

# The offline tests of the release plan, so a change that breaks it fails on its pull request
# rather than on the next merge to main.
release-plan-test: ## Test the notes release plan
	.github/scripts/release/test/pending_test.sh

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
