#!/usr/bin/env bash
# Remembers what /review-ticket last reviewed on this branch, so the first
# review of a ticket is full and later ones cover only what changed since.
#
#   last         print the last reviewed snapshot, or nothing if there is none
#   take         snapshot the working tree, uncommitted and new files
#                included, and print its commit; the real index is untouched
#   save <sha>   record that snapshot as reviewed
#
# Snapshots are local refs under refs/conclave/reviewed/, one per branch. A
# plain push never sends them. Ignored files are never in one.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

branch=$(git symbolic-ref --quiet --short HEAD) || { echo "not on a branch" >&2; exit 1; }
[ "$branch" != main ] || { echo "on main, not a ticket branch" >&2; exit 1; }
ref="refs/conclave/reviewed/$branch"

case "${1:-}" in
last)
	git rev-parse --verify --quiet "$ref^{commit}" || true
	;;
take)
	dir=$(mktemp -d)
	trap 'rm -rf "$dir"' EXIT
	export GIT_INDEX_FILE="$dir/index"
	git read-tree HEAD
	git add -A
	git commit-tree "$(git write-tree)" -p HEAD -m "reviewed state of $branch"
	;;
save)
	git update-ref "$ref" "${2:?usage: save <sha>}^{commit}"
	;;
*)
	echo "usage: $0 last | take | save <sha>" >&2
	exit 2
	;;
esac
