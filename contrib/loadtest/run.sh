#!/bin/sh
# The load test: a server on a database like that of a large organization, with
# synthetic people only. The database stays in the container syncbinder-loadtest
# for the next run, on a port of this computer that nobody else reaches.
# "run.sh stop" removes it.
#
#   LOAD_SHARE   part of the people, 0.01 for a quick look; it counts when the
#                database is made, and has to stay the same after that (1)
#   LOAD_PERIOD  how long each measurement takes (5s)
#   LOAD_ONLY    only the measurements with this in their name
set -eu
cd "$(dirname "$0")/../.."

DOCKER=${DOCKER:-docker}
PG_IMAGE=${PG_IMAGE:-postgres:18-alpine@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5}
PLATFORM=${PG_PLATFORM:-linux/$("$DOCKER" version --format '{{.Server.Arch}}')}
name=syncbinder-loadtest

if [ "${1:-}" = stop ]; then
	exec "$DOCKER" rm -f -v "$name"
fi

if ! "$DOCKER" inspect "$name" >/dev/null 2>&1; then
	"$DOCKER" run -d --name "$name" --platform "$PLATFORM" -p 127.0.0.1::5432 --shm-size 1g \
		-e POSTGRES_USER=syncbinder -e POSTGRES_HOST_AUTH_METHOD=trust \
		"$PG_IMAGE" -c shared_buffers=2GB -c max_wal_size=2GB -c random_page_cost=1.1 >/dev/null
fi

"$DOCKER" start "$name" >/dev/null

# Only the final server listens on TCP, not the one that initializes.
i=0
until "$DOCKER" exec "$name" pg_isready -q -h 127.0.0.1 -U syncbinder; do
	i=$((i + 1))
	if [ "$i" -ge 90 ]; then
		echo "loadtest: the server did not become ready" >&2
		exit 1
	fi
	sleep 1
done

SYNCBINDER_PG_URL="postgres://syncbinder@$("$DOCKER" port "$name" 5432/tcp | head -n 1)/postgres?pool_max_conns=20&jit=off"
export SYNCBINDER_PG_URL

exec go test -tags 'pgtest loadtest' -count=1 -timeout 2h -v -run '^TestLoad$' ./internal/server
