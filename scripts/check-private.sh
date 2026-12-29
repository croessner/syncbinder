#!/usr/bin/env bash
#
# Copyright (C) 2026 Christian Rößner
#
# SPDX-License-Identifier: GPL-3.0-only
#
# check-private refuses secrets and data of a private environment.
#
#   check-private.sh --staged         what the next commit adds
#   check-private.sh --message FILE   a commit message
#   check-private.sh --range RANGE    everything the commits of RANGE add
#   check-private.sh --tree           all tracked files
#
# Private patterns (own hosts, addresses, paths) are read from
# scratch/private-patterns.txt, one extended regular expression per line.
# That file is not tracked, because it would publish what it protects. The
# first three modes, which the Git hooks use, fail without it; a contributor
# without private names creates an empty one. A finding names file and line of
# the pattern list, never the matched text.

set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

patterns="${PRIVATE_PATTERNS:-scratch/private-patterns.txt}"

# Forms of secrets that never belong into a repository. Tests build such values at run time.
secrets=(
	'-----BEGIN ([A-Z]+ )*PRIVATE KEY'
	'(ghp|gho|ghs|ghu|ghr)_[0-9A-Za-z]{30,}'
	'github_pat_[0-9A-Za-z_]{30,}'
	'A(KI|SI)A[0-9A-Z]{16}'
	'xox[abprs]-[0-9A-Za-z-]{10,}'
	'sk-[0-9A-Za-z_-]{24,}'
	'eyJ[0-9A-Za-z_-]{10,}\.eyJ[0-9A-Za-z_-]{10,}'
	'nap-[0-9a-hjkmnp-tv-z]{25}'
	'[a-z][a-z0-9+.-]*://[^/ :@<>$"]+:[^/ @<>$"{]{6,}@'
)

usage() {
	sed -n '7,13p' "$0" >&2
	exit 2
}

need_patterns() {
	if [[ ! -f "$patterns" ]]; then
		echo "check-private: FAIL: $patterns is missing. Create it with your own host names, or empty if you have none." >&2
		exit 1
	fi
}

mode="${1:-}"
input="$(mktemp)"
trap 'rm -f "$input"' EXIT

# additions keeps added lines and the names of changed files.
additions() {
	grep -aE '^(\+|rename to |copy to )' || true
}

case "$mode" in
--staged)
	need_patterns
	git diff --cached --no-color --no-ext-diff --text -U0 | additions >"$input"
	;;
--message)
	[[ $# -eq 2 ]] || usage
	need_patterns
	grep -v '^#' "$2" >"$input" || true
	;;
--range)
	[[ $# -ge 2 ]] || usage
	need_patterns
	shift
	git log --no-color --no-ext-diff --text -U0 -m -p --format='+%B' "$@" >"$input.log"
	additions <"$input.log" >"$input"
	git log --format='%B' "$@" >>"$input"
	rm -f "$input.log"
	;;
--tree)
	git ls-files >"$input"
	git ls-files -z | xargs -0 cat -- >>"$input"
	;;
*) usage ;;
esac

failed=0

for i in "${!secrets[@]}"; do
	if LC_ALL=C grep -aqE -e "${secrets[$i]}" "$input"; then
		echo "check-private: FAIL: a secret of form $((i + 1)) in check-private.sh ($mode)" >&2
		failed=1
	fi
done

if [[ -f "$patterns" ]]; then
	number=0
	while IFS= read -r pattern || [[ -n "$pattern" ]]; do
		number=$((number + 1))
		[[ -z "$pattern" || "$pattern" == \#* ]] && continue
		status=0
		LC_ALL=C grep -aqiE -e "$pattern" "$input" || status=$?
		if [[ $status -eq 0 ]]; then
			echo "check-private: FAIL: private pattern in line $number of $patterns ($mode)" >&2
			failed=1
		elif [[ $status -gt 1 ]]; then
			echo "check-private: FAIL: line $number of $patterns is no valid expression" >&2
			failed=1
		fi
	done <"$patterns"
fi

if [[ -n "$(git ls-files -- scratch)" ]]; then
	echo "check-private: FAIL: scratch/ is tracked" >&2
	failed=1
fi

exit "$failed"
