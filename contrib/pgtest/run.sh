#!/bin/sh
# The tests with build tag pgtest against an isolated PostgreSQL: a throwaway volume, no network in
# either container, no TCP listener, trust only on the Unix socket inside
# the volume. Only synthetic data is written. The containers and the
# volume are removed on exit. The volume syncbinder-pgtest-cache keeps the
# compiled packages for the next run.
#
# The tests run in a Debian Go image with a C toolchain, so the race
# detector covers them.
set -eu
cd "$(dirname "$0")/../.."

DOCKER=${DOCKER:-docker}
# Pinned by index digest (docs/developers/toolchain.md).
PG_IMAGE=${PG_IMAGE:-postgres:18-alpine@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5}
PG_GO_IMAGE=${PG_GO_IMAGE:-golang:1.27.5-trixie}
PG_HELPER_IMAGE=${PG_HELPER_IMAGE:-alpine:3.24}
PLATFORM=${PG_PLATFORM:-linux/$("$DOCKER" version --format '{{.Server.Arch}}')}

name=syncbinder-pgtest-$$
cleanup() {
	"$DOCKER" rm -f "$name" >/dev/null 2>&1 || true
	"$DOCKER" volume rm -f "$name" >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 1' INT TERM

"$DOCKER" volume create "$name" >/dev/null
# The server's user is uid 70; the data and socket directories are its own.
"$DOCKER" run --rm --network none -v "$name":/v \
	-v syncbinder-pgtest-cache:/cache "$PG_HELPER_IMAGE" \
	sh -euc 'mkdir -p /v/data /v/sock; chown 70:70 /v/data /v/sock /cache; chmod 0700 /v/data /v/sock'

echo "pgtest: postgresql (no network, socket only)"
"$DOCKER" run -d --name "$name" --network none --platform "$PLATFORM" -v "$name":/v \
	-e PGDATA=/v/data -e POSTGRES_USER=syncbinder -e POSTGRES_HOST_AUTH_METHOD=trust \
	"$PG_IMAGE" -c listen_addresses='' -c unix_socket_directories=/var/run/postgresql,/v/sock >/dev/null

# The entrypoint initializes with a temporary server, then starts the
# final one: wait for the end of initialization, then for readiness.
i=0
until "$DOCKER" logs "$name" 2>&1 | grep -q 'init process complete' &&
	"$DOCKER" exec "$name" pg_isready -q -h /v/sock -U syncbinder; do
	i=$((i + 1))
	if [ "$i" -ge 90 ]; then
		echo "pgtest: the server did not become ready" >&2
		"$DOCKER" logs "$name" 2>&1 | tail -20 >&2
		exit 1
	fi
	sleep 1
done

# The tests connect as an ordinary role that may create in its own database only.
"$DOCKER" exec "$name" psql -q -v ON_ERROR_STOP=1 -h /v/sock -U syncbinder -d syncbinder \
	-c 'CREATE ROLE sb_test LOGIN NOSUPERUSER CREATEDB NOCREATEROLE'

echo "pgtest: tests ($PLATFORM, no network, uid 70, race detector)"
"$DOCKER" run --rm --network none --platform "$PLATFORM" --user 70:70 \
	-v "$PWD":/src:ro -v "$(go env GOMODCACHE)":/gomod:ro -v "$name":/v -v syncbinder-pgtest-cache:/cache \
	-e GOMODCACHE=/gomod -e GOPROXY=off -e GOFLAGS="-mod=readonly -buildvcs=false" \
	-e GOCACHE=/cache -e HOME=/tmp -e GOTOOLCHAIN=local -e CGO_ENABLED=1 \
	-e SYNCBINDER_PG_SOCKET=/v/sock -e SYNCBINDER_PG_USER=sb_test -e PGTEST_RUN="${PGTEST_RUN:-.}" \
	-w /src "$PG_GO_IMAGE" sh -c 'exec go test -race -tags pgtest -count=1 -run "$PGTEST_RUN" ./...'
