#!/usr/bin/env bash
#
# Copyright (C) 2026 Christian Rößner
#
# SPDX-License-Identifier: GPL-3.0-only
#
# install-hooks installs the local Git hooks:
#   pre-commit: check-private --staged, then make fmt-check vet once Go code exists
#   commit-msg: check-private --message
#   pre-push:   check-private --range over all commits the remote does not have
# An existing hook that SyncBinder did not install is preserved and reported
# as a conflict.

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
if hooks_path="$(git config --get core.hooksPath)"; then
	echo "install-hooks: core.hooksPath is set to '$hooks_path'; refusing to write shared hooks. Add the checks there manually." >&2
	exit 1
fi
hooks="$(git rev-parse --git-common-dir)/hooks"
marker="# syncbinder-managed-hook"
mkdir -p "$hooks"

conflicts=0

# install_hook writes one hook; its body comes from standard input.
install_hook() {
	local path="$hooks/$1"

	if [[ -e "$path" ]] && ! grep -qF "$marker" "$path"; then
		echo "install-hooks: CONFLICT: $path exists and was not installed by SyncBinder; left unchanged" >&2
		conflicts=1
		cat >/dev/null
		return
	fi

	# shellcheck disable=SC2016 # the hook expands it, not this script
	{
		printf '#!/usr/bin/env bash\n%s\nset -euo pipefail\ncd "$(git rev-parse --show-toplevel)"\n' "$marker"
		cat
	} >"$path"
	chmod +x "$path"
	echo "install-hooks: installed $1"
}

install_hook pre-commit <<'EOF'
./scripts/check-private.sh --staged
if [[ -f go.mod ]]; then
	make --no-print-directory fmt-check vet
fi
EOF

install_hook commit-msg <<'EOF'
exec ./scripts/check-private.sh --message "$1"
EOF

install_hook pre-push <<'EOF'
while read -r _ local_sha _ remote_sha; do
	[[ "$local_sha" =~ ^0+$ ]] && continue
	if [[ "$remote_sha" =~ ^0+$ ]] || ! git cat-file -e "$remote_sha" 2>/dev/null; then
		./scripts/check-private.sh --range "$local_sha"
	else
		./scripts/check-private.sh --range "$remote_sha..$local_sha"
	fi
done
EOF

if [[ $conflicts -ne 0 ]]; then
	echo "install-hooks: resolve the conflicts above by merging the hooks manually" >&2
	exit 1
fi

echo "install-hooks: done (repository $root)"
