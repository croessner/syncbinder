#!/usr/bin/env bash
#
# Copyright (C) 2026 Christian Rößner
#
# SPDX-License-Identifier: GPL-3.0-only
#
# toolchain-selftest proves that the guardrails fail closed. It copies the
# current tree (tracked and untracked, non-ignored files) into a temporary
# Git repository, first runs guardrails there as a positive control, then
# injects one defect per case and expects the named check to fail with its
# specific diagnostic. Each case starts from a pristine copy. The real
# checkout is never modified. Requires the tools of `make guardrails` plus
# govulncheck and Syft for the release cases.

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d)"
cleanup() { rm -rf -- "${tmp:?}"; }
trap cleanup EXIT

work="$tmp/work"
mkdir -p "$work"
(cd "$root" && git ls-files -z --cached --others --exclude-standard | tar --null -T - -cf -) | tar -xf - -C "$work"
cd "$work"
git init -q
git add -A
git -c user.name=selftest -c user.email=selftest@example.invalid commit -qm baseline

pass=0
fail=0

commit() { git -c user.name=selftest -c user.email=selftest@example.invalid commit -qam "$1"; }

reset_copy() {
	git checkout -q -- .
	git clean -fdxq
}

ok() {
	echo "selftest: ok: $1"
	pass=$((pass + 1))
}

bad() {
	echo "selftest: FAIL: $1"
	# The failed tests may stand far above the end.
	{ grep -E '^ *--- FAIL|_test\.go:[0-9]+: |DATA RACE|^panic: ' "$tmp/out" | head -n 20 || true; tail -n 8 "$tmp/out"; } | sed 's/^/    /'
	fail=$((fail + 1))
}

# expect_fail <name> <pattern> <command...>: the command must exit non-zero
# and print a line matching the extended regular expression pattern, so an
# unrelated failure does not count.
expect_fail() {
	local name="$1" pattern="$2"
	shift 2
	if "$@" >"$tmp/out" 2>&1; then
		bad "$name: check passed but must fail"
	elif ! grep -q -E -- "$pattern" "$tmp/out"; then
		bad "$name: failed without the expected diagnostic /$pattern/"
	else
		ok "$name"
	fi
	reset_copy
}

# expect_pass <name> <command...>: positive control.
expect_pass() {
	local name="$1"
	shift
	if "$@" >"$tmp/out" 2>&1; then
		ok "$name"
	else
		bad "$name: must pass"
	fi
}

m() { make --no-print-directory -s "$@"; }

expect_pass "baseline guardrails pass in the copy" m guardrails
reset_copy

printf 'package buildinfo\nfunc   ugly( ) {}\n' >internal/buildinfo/ugly.go
before="$(git hash-object internal/buildinfo/ugly.go)"
if m fmt-check >"$tmp/out" 2>&1; then
	bad "unformatted file must fail fmt-check"
elif [[ "$(git hash-object internal/buildinfo/ugly.go)" != "$before" ]]; then
	bad "fmt-check modified the file"
elif ! grep -q 'unformatted files' "$tmp/out"; then
	bad "fmt-check failed without naming unformatted files"
else
	ok "unformatted file fails fmt-check unchanged"
fi
expect_pass "make fix repairs the formatting" m fix
expect_pass "fmt-check passes after make fix" m fmt-check
reset_copy

printf '//go:build ignore\n\npackage x\nfunc {\n' >internal/buildinfo/broken.go
expect_fail "unparsable build-ignored file fails fmt-check" 'gofmt reported errors' m fmt-check

# shellcheck disable=SC2016 # the literal is the finding under test
printf '\necho $undefined_and_unquoted\n' >>scripts/fuzz.sh
expect_fail "a ShellCheck finding in a tracked script fails check-scripts" 'SC2154|SC2086' m check-scripts

expect_fail "wrong pinned tool version fails check-tools" 'go +FAIL' m check-tools TOOLS=go GO_VERSION=1.0.0

sed -i.bak 's/^go .*/go 1.26.0/' go.mod && rm go.mod.bak
expect_fail "go.mod directive differing from the pinned Go fails" 'go.mod +FAIL' m check-tools TOOLS=go

echo '[x](docs/nope.md#a)' >>README.md
expect_fail "broken link fails check-docs" 'FAIL README.md:.*target does not exist' go run ./tools/checklinks .

key="-----BEGIN PRIVATE"" KEY-----"
printf 'x\n%s\n' "$key" >docs/key.md && git add docs/key.md
expect_fail "a private key in a tracked file fails check-private" 'check-private: FAIL: a secret' m check-private
git reset -q --hard

expect_fail "the commit hook check needs the list of private names" 'private-patterns.txt is missing' ./scripts/check-private.sh --staged

mkdir -p scratch && printf 'private\\.example\n' >scratch/private-patterns.txt
printf 'mail.private.example\n' >docs/host.md && git add docs/host.md
expect_fail "a private name in a staged change is refused" 'private pattern in line 1' ./scripts/check-private.sh --staged
git reset -q --hard

mkdir -p api && printf 'info: {}\n' >api/service.yaml
expect_fail "any file under api/ needs a contract check" 'check-openapi: FAIL' m check-openapi

mkdir -p spec && printf "openapi: '3.1.0'\n" >spec/service.yaml
expect_fail "quoted OpenAPI version without a check fails" 'check-openapi: FAIL' m check-openapi

printf '{"info":{"title":"x"},"openapi":"3.0.0"}\n' >admin.json
expect_fail "OpenAPI JSON without a check fails" 'check-openapi: FAIL' m check-openapi

mkdir -p proto && printf 'syntax = "proto3";\n' >proto/x.proto
expect_fail "Protobuf contract without a check fails" 'check-protobuf: FAIL' m check-proto

printf 'package buildinfo\nfunc TestBroken(t *testing.T) { undefined() }\n' >internal/buildinfo/zz_broken_test.go
expect_fail "a package whose tests do not compile fails make fuzz" 'fuzz: FAIL: cannot list fuzz targets' m fuzz FUZZTIME=1s

sed -i.bak 's/^LDFLAGS   := .*/LDFLAGS   :=/' Makefile && rm Makefile.bak
expect_fail "broken version injection fails build-check" 'build-check: FAIL: .*--version' m build-check

printf '#!/bin/sh\ntouch stray-file\nexec go "$@"\n' >"$tmp/fakego" && chmod +x "$tmp/fakego"
expect_fail "a check that modifies the tree fails guardrails" 'checks modified the working tree' m guardrails GO="$tmp/fakego"

expect_fail "make -i is refused" 'make -i is not supported' m -i guardrails

# The same with the plain invocation, whose MAKEFLAGS layout differs on Make 3.81.
expect_fail "plain make -i is refused" 'make -i is not supported' make -i test
expect_fail "MAKEFLAGS=i is refused" 'make -i is not supported' env MAKEFLAGS=i make test

printf 'package buildinfo\n\nimport "testing"\n\nfunc TestSelftestFailure(t *testing.T) { t.Fatal("injected") }\n' >internal/buildinfo/fail_test.go
expect_fail "make -k guardrails fails on a failing test" 'TestSelftestFailure' m -k guardrails

touch untracked-file
expect_fail "release refuses an untracked file" 'untracked files present' m release-artifacts VERSION=0.0.0-selftest

printf 'package buildinfo\n\n// Hidden is a test symbol.\nconst Hidden = 1\n' >internal/buildinfo/zz_hidden.go
echo 'internal/buildinfo/zz_hidden.go' >>.git/info/exclude
expect_fail "release refuses a file hidden by ignore rules" 'zz_hidden.go' m release-artifacts VERSION=0.0.0-selftest
sed -i.bak '/zz_hidden.go/d' .git/info/exclude && rm .git/info/exclude.bak

expect_fail "release refuses VERSION=dev" 'VERSION other than dev' m release-artifacts VERSION=dev

# Release candidate cases. A good candidate is the positive control.
expect_pass "govulncheck on the clean copy" m govulncheck
expect_pass "release artifacts on the clean copy" m release-artifacts VERSION=0.0.0-selftest
expect_pass "SBOMs on the clean copy" m sbom
expect_pass "complete candidate verifies" m release-verify VERSION=0.0.0-selftest
keep="$tmp/dist-good"
cp -R dist "$keep"

restore() { cp -R "$keep" dist; }

rm dist/sbom/syncbinder.spdx.json
expect_fail "missing SBOM blocks the release" 'syncbinder: SBOM missing' m release-verify VERSION=0.0.0-selftest
restore

printf 'x' >>dist/bin/syncbinder
expect_fail "tampered binary blocks the release" 'syncbinder: digest' m release-verify VERSION=0.0.0-selftest
restore

expect_fail "wrong VERSION blocks the release" 'CANDIDATE version' m release-verify VERSION=0.0.1-selftest
restore

printf '// change\n' >>internal/buildinfo/buildinfo.go
commit later
expect_fail "candidate from another revision blocks the release" 'not produced for the clean revision|CANDIDATE revision' m release-verify VERSION=0.0.0-selftest
restore

# A fresh candidate on the new revision with the old scan result must fail.
m release-artifacts VERSION=0.0.0-selftest >/dev/null 2>&1 && m sbom >/dev/null 2>&1 && cp "$keep/govulncheck.json" "$keep/govulncheck.revision" dist/
expect_fail "stale govulncheck result blocks the release" 'not produced for the clean revision' m release-verify VERSION=0.0.0-selftest

echo "selftest: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
