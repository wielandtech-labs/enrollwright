#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Checks that every commit in a range is signed off by its author.
# Usage: scripts/check-signoff.sh <base> <head>
set -eu

commits=$(git rev-list --no-merges "$1..$2")
failed=0
for commit in $commits; do
	author=$(git show -s --format='%ae' "$commit")
	if ! git show -s --format='%(trailers:key=Signed-off-by,valueonly)' "$commit" |
		grep -qiF "<$author>"; then
		git show -s --format='%h %s: not signed off by its author' "$commit"
		failed=1
	fi
done
if [ "$failed" -ne 0 ]; then
	echo "Sign off with 'git commit -s'. See CONTRIBUTING.md."
fi
exit "$failed"
