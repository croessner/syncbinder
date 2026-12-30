# SyncBinder engineering toolchain. See docs/developers/toolchain.md.
#
# Read-only checks never modify tracked files. Only `make fix` and the
# generate targets rewrite files.

include tools/versions.mk

SHELL := /bin/bash

# -i (ignore errors) would turn a failed check into a pass, so refuse it.
# GNU Make 4 lists single-letter flags as the first word of MAKEFLAGS
# ("is"), GNU Make 3.81 as a dash word (" --no-print-directory -si").
# GNU Make 3.81 uses the bare first word too unless a long option is present.
MAKEFLAGS_SHORT := $(filter-out -% %=%,$(firstword $(MAKEFLAGS)))
ifneq (,$(filter 3.%,$(MAKE_VERSION)))
MAKEFLAGS_SHORT += $(filter-out --%,$(filter -%,$(MAKEFLAGS)))
endif
ifneq (,$(findstring i,$(MAKEFLAGS_SHORT)))
$(error make -i is not supported: it would turn failed checks into a pass)
endif

GO            ?= go
GOLANGCI_LINT ?= golangci-lint
GOVULNCHECK   ?= govulncheck
SYFT          ?= syft
DOCKER        ?= docker
ACTIONLINT    ?= actionlint
SHELLCHECK    ?= shellcheck

# VERSION is supplied externally. Empty means a local build that reports "dev".
VERSION ?=
MODULE  := github.com/croessner/syncbinder
BIN_DIR ?= bin
# DIST_DIR is deleted by release-guardrails, so it must be a plain directory
# name inside the repository.
DIST_DIR ?= dist

ALL_ROLES := $(sort $(patsubst cmd/%/,%,$(wildcard cmd/syncbinder*/)))
ROLES     ?= $(ALL_ROLES)
# The only place that injects VERSION. Every build path goes through `build`.
LDFLAGS   := $(if $(VERSION),-X $(MODULE)/internal/buildinfo.Version=$(VERSION))

export GOFLAGS := -mod=readonly
export CGO_ENABLED ?= 0

TOOL_ENV = GO="$(GO)" GOLANGCI_LINT="$(GOLANGCI_LINT)" GOVULNCHECK="$(GOVULNCHECK)" SYFT="$(SYFT)" \
	ACTIONLINT="$(ACTIONLINT)" SHELLCHECK="$(SHELLCHECK)" SHELLCHECK_VERSION="$(SHELLCHECK_VERSION)" GO_VERSION="$(GO_VERSION)" GOLANGCI_LINT_VERSION="$(GOLANGCI_LINT_VERSION)" \
	GOVULNCHECK_VERSION="$(GOVULNCHECK_VERSION)" SYFT_VERSION="$(SYFT_VERSION)" ACTIONLINT_VERSION="$(ACTIONLINT_VERSION)"

.DEFAULT_GOAL := build

.PHONY: help build build-check fix fmt-check vet lint-config lint test race fuzz pgtest loadtest alert-rules image \
	check-tools check-docs check-openapi check-proto generate-proto check-generate check-workflows check-scripts check-private \
	guardrails guardrails-run govulncheck sbom release-artifacts release-archives release-guardrails \
	release-verify toolchain-selftest check-dist-dir install-hooks clean

help:
	@echo "Targets: build build-check fix fmt-check vet lint test race pgtest loadtest check-generate"
	@echo "         guardrails govulncheck sbom release-guardrails install-hooks clean"
	@echo "Roles:   $(ALL_ROLES)"

## build: build the roles (default: all) into $(BIN_DIR) with one VERSION.
build:
	@test -n "$(ROLES)" || { echo "build: no role programs under cmd/"; exit 1; }
	@for role in $(ROLES); do \
		case " $(ALL_ROLES) " in (*" $$role "*) ;; (*) echo "build: unknown role $$role"; exit 1;; esac; \
	done
	@mkdir -p "$(BIN_DIR)"
	@set -e; for role in $(ROLES); do \
		echo "==> go build $$role"; \
		$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$(BIN_DIR)/$$role" "./cmd/$$role"; \
	done

## build-check: one total and one build per role through `make build`, shared VERSION,
## --version without configuration, the dev fallback and import boundaries.
build-check:
	@GO="$(GO)" MAKE="$(MAKE)" ./scripts/build-check.sh $(ALL_ROLES)

## fix: apply Go fixes, formatting and module tidying. Never part of guardrails.
fix:
	$(GO) fix ./...
	"$$($(GO) env GOROOT)/bin/gofmt" -w $$(git ls-files --cached --others --exclude-standard '*.go')
	$(GO) mod tidy

## fmt-check: fail on unformatted or unparsable Go files or an untidy go.mod, without changing them.
fmt-check:
	@GO="$(GO)" ./scripts/fmt-check.sh

vet:
	$(GO) vet ./...

lint-config:
	$(GOLANGCI_LINT) config verify

lint: lint-config
	$(GOLANGCI_LINT) run ./...

test:
	$(GO) test -count=1 ./...

race:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

## fuzz: run every fuzz target for FUZZTIME (default 10s) each.
fuzz:
	GO=$(GO) FUZZTIME=$(or $(FUZZTIME),10s) scripts/fuzz.sh

## pgtest: every test that needs PostgreSQL, against a throwaway server in Docker
## (no network, socket only).
pgtest:
	@[ -x contrib/pgtest/run.sh ] || { echo "pgtest: FAIL: contrib/pgtest/run.sh is missing or not executable"; exit 1; }
	contrib/pgtest/run.sh

## loadtest: measure a server on the database of a large organization (contrib/loadtest).
loadtest:
	contrib/loadtest/run.sh

## alert-rules: check and test the alert rules (contrib/prometheus) with the promtool of the pinned Prometheus image.
PROMETHEUS_IMAGE ?= quay.io/prometheus/prometheus:v3.16.0
PROMTOOL = $(DOCKER) run --rm --network none -v "$(CURDIR)/contrib/prometheus:/rules:ro" -w /rules --entrypoint /bin/promtool $(PROMETHEUS_IMAGE)
alert-rules:
	$(PROMTOOL) check rules syncbinder-alerts.yml
	$(PROMTOOL) test rules syncbinder-alerts_test.yml

## check-tools: require the pinned tool versions and print them.
check-tools:
	@$(TOOL_ENV) ./scripts/check-tools.sh $(TOOLS)

check-docs:
	$(GO) run ./tools/checklinks .

## check-openapi: compare the OpenAPI contracts with their reviewed baselines (record with: go run ./tools/openapicheck -write).
check-openapi:
	@./scripts/check-contract.sh openapi
	@if ls docs/api/*.yaml >/dev/null 2>&1; then $(GO) run ./tools/openapicheck; fi

PROTO_ENV = PROTOC_VERSION="$(PROTOC_VERSION)" PROTOC_GEN_GO_VERSION="$(PROTOC_GEN_GO_VERSION)" PROTOC_GEN_GO_GRPC_VERSION="$(PROTOC_GEN_GO_GRPC_VERSION)"

check-proto:
	@$(PROTO_ENV) ./scripts/check-proto.sh

## generate-proto: regenerate internal/nauthilus with the pinned generators and record the sums.
generate-proto:
	@$(PROTO_ENV) ./scripts/check-proto.sh --write

check-generate: check-docs check-openapi check-proto

## check-workflows: validate the GitHub Actions workflows with the pinned actionlint.
check-workflows:
	$(ACTIONLINT)

## check-scripts: run the pinned ShellCheck on every tracked shell script.
check-scripts:
	@git ls-files -z -- '*.sh' | xargs -0 $(SHELLCHECK) -x

## check-private: refuse secrets, and private names where scratch/private-patterns.txt lists them.
check-private:
	@./scripts/check-private.sh --tree

## guardrails: the read-only CI gate. Fails if any tracked or untracked file changes.
## MAKEFLAGS is cleared for the inner run so that -i or -k cannot turn failures into a pass.
guardrails:
	@before="$$(./scripts/tree-snapshot.sh)" || exit 1; \
	env -u MAKEFLAGS -u MFLAGS $(MAKE) --no-print-directory guardrails-run TOOLS="go golangci-lint actionlint" \
		$(foreach v,GO GOLANGCI_LINT ACTIONLINT DOCKER,$(v)="$($(v))") || exit 1; \
	after="$$(./scripts/tree-snapshot.sh)" || exit 1; \
	if [ "$$before" != "$$after" ]; then echo "guardrails: checks modified the working tree"; \
		diff <(echo "$$before") <(echo "$$after"); exit 1; fi; \
	echo "guardrails: PASSED"

guardrails-run: check-tools check-private fmt-check vet lint check-workflows check-scripts build-check test race pgtest alert-rules check-generate

check-dist-dir:
	@[[ "$(DIST_DIR)" =~ ^[A-Za-z0-9_][A-Za-z0-9_-]*$$ ]] || { echo "DIST_DIR must be a plain directory name, got '$(DIST_DIR)'"; exit 1; }

## govulncheck: scan code and tests with the pinned scanner and record the database snapshot.
govulncheck:
	@$(MAKE) --no-print-directory check-tools TOOLS="go govulncheck"
	@mkdir -p "$(DIST_DIR)"
	@$(GOVULNCHECK) -test -format json ./... > "$(DIST_DIR)/govulncheck.json"
	@{ echo "revision $$(git rev-parse HEAD)"; \
		if DIST_DIR="$(DIST_DIR)" ./scripts/release-preflight.sh --tree-only >/dev/null 2>&1; then echo "clean true"; else echo "clean false"; fi; \
	} > "$(DIST_DIR)/govulncheck.revision"
	@./scripts/govulncheck-report.sh "$(DIST_DIR)/govulncheck.json"

## image: the container image of every program (contrib/image/Dockerfile) as
## $(IMAGE):$(VERSION), for the local Docker daemon. Publishes nothing.
IMAGE ?= syncbinder
image:
	@test -n "$(VERSION)" || { echo "image: VERSION is required"; exit 1; }
	@grep -q '^ARG GO_IMAGE=golang:$(GO_VERSION)-' contrib/image/Dockerfile || { echo "image: FAIL: contrib/image/Dockerfile does not build with Go $(GO_VERSION)"; exit 1; }
	$(DOCKER) build -f contrib/image/Dockerfile --build-arg VERSION="$(VERSION)" -t "$(IMAGE):$(VERSION)" .

## release-artifacts: build candidate binaries from a clean commit with an explicit VERSION.
release-artifacts: check-dist-dir
	@VERSION="$(VERSION)" DIST_DIR="$(DIST_DIR)" ./scripts/release-preflight.sh
	@$(MAKE) --no-print-directory build ROLES="$(ALL_ROLES)" BIN_DIR="$(DIST_DIR)/bin" VERSION="$(VERSION)"
	@VERSION="$(VERSION)" DIST_DIR="$(DIST_DIR)" ./scripts/release-artifacts.sh $(ALL_ROLES)

## release-archives: the files of a GitHub release in $(DIST_DIR)/archives: programs and manual
## pages per platform, the source SBOM and the digests. Publishes nothing.
release-archives: release-artifacts
	@$(MAKE) --no-print-directory sbom
	@VERSION="$(VERSION)" DIST_DIR="$(DIST_DIR)" MAKE="$(MAKE)" ./scripts/release-archives.sh $(ALL_ROLES)

## sbom: source and per-binary SBOMs for the candidate in $(DIST_DIR).
sbom:
	@$(MAKE) --no-print-directory check-tools TOOLS="syft"
	@SYFT="$(SYFT)" DIST_DIR="$(DIST_DIR)" ./scripts/sbom.sh

## release-guardrails: local release dry run. Publishes nothing and grants no deployment authority.
release-guardrails: check-dist-dir
	@VERSION="$(VERSION)" DIST_DIR="$(DIST_DIR)" ./scripts/release-preflight.sh
	rm -rf -- "./$(DIST_DIR)"
	$(MAKE) --no-print-directory guardrails
	$(MAKE) --no-print-directory govulncheck
	$(MAKE) --no-print-directory release-artifacts
	$(MAKE) --no-print-directory sbom
	@$(MAKE) --no-print-directory release-verify

## release-verify: verify an existing candidate in $(DIST_DIR) against HEAD and VERSION.
release-verify: check-dist-dir
	@VERSION="$(VERSION)" DIST_DIR="$(DIST_DIR)" ./scripts/verify-release.sh $(ALL_ROLES)

## toolchain-selftest: inject one defect per case into a temporary copy and expect each check to fail.
toolchain-selftest:
	@./scripts/toolchain-selftest.sh

install-hooks:
	@./scripts/install-hooks.sh

clean: check-dist-dir
	@[[ "$(BIN_DIR)" =~ ^[A-Za-z0-9_][A-Za-z0-9_-]*$$ ]] || { echo "BIN_DIR must be a plain directory name"; exit 1; }
	rm -rf -- "./$(BIN_DIR)" "./$(DIST_DIR)"
