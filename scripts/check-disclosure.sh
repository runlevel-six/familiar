#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# check-disclosure.sh: flag text that may describe a real installation (AGENTS.md, "Public repository
# disclosure policy"). The private denylist (check-private.sh) catches names; this catches the shape of
# operational evidence that names nothing: live measurements, times of day, rollout lines. A hit is a
# prompt to move the evidence to the private ledger and publish the software outcome; it is not proof.
#
#   (default)        the lines added by the staged diff
#   --msg FILE       a commit message file (used by the commit-msg hook)
#   --range A..B     the lines added in a commit range, plus those commits' messages (CI)
#   --all            every line of the tracked prose files (a sweep)
#   --self-test      the check against its own examples
#
# A line that is clearly labelled synthetic, or that states the repository's own configuration (a quota, a
# threshold), may carry the marker "disclosure: synthetic" or "disclosure: configuration" to pass.
# Only prose is read: Markdown, text files and commit messages.
set -euo pipefail

root="$(git rev-parse --show-toplevel)"
cd "$root"

# Each pattern: a regular expression (grep -E, case-insensitive) and why it is flagged.
patterns=(
	'\b([01]?[0-9]|2[0-3]):[0-5][0-9](:[0-5][0-9])? ?UTC\b|a time of day (when something ran on the site)'
	'\bdeployed( on)? 20[0-9]{2}-[0-9]{2}-[0-9]{2}|a dated rollout'
	'familiar-deploy #[0-9]+|a deploy-repository change (rollout history)'
	'\bpods? (was |were )?(ready|restarted|rolled( out)?)( at| after| in|;|,|\.|$)|a live rollout observation'
	'[0-9]+(\.[0-9]+)? ?% (of (the )?(node|cluster)|requested|used|in use|utili[sz](ed|ation)|full)\b|a live capacity figure'
	'[0-9]+(\.[0-9]+)? ?(GiB|MiB|TiB|GB|TB) (requested|used|free|in use|of headroom|headroom|left)\b|a live capacity figure'
	'\b(upgraded|now running|running|now on) (to )?v?[0-9]+\.[0-9]+(\.[0-9]+)?\b|a version observed on the site'
	'\b(following|followed) [0-9]+ containers\b|a live count'
	'\b[0-9]+ (entities|relations|pods|nodes|namespaces) (observed|seen|collected|on the (site|cluster))\b|a live inventory count'
)

scan() { # scan LABEL: stdin is "where<TAB>text" lines; one grep per pattern over all of them
	local label=$1 hits=0 in p re why
	in=$(mktemp)
	grep -v -E 'disclosure: (synthetic|configuration)' > "$in" || true
	for p in "${patterns[@]}"; do
		re=${p%|*}; why=${p##*|}
		# Match the text column only (after the first tab).
		while IFS=$'\t' read -r where text; do
			printf 'check-disclosure: %s %s: %s\n    %s\n' "$label" "$where" "$why" "${text:0:160}" >&2
			hits=1
		done < <(grep -iE -- $'^[^\t]*\t.*('"$re"')' "$in" || true)
	done
	rm -f "$in"
	return "$hits"
}

prose='[.](md|txt)$'

added_lines() { # added_lines DIFF-ARGS...: "file:line<TAB>text" for added lines of prose files
	git diff --unified=0 --no-color "$@" | awk -v prose="$prose" '
		/^\+\+\+ / { f = substr($0, 7); next }
		/^@@ / { split($3, a, ","); n = substr(a[1], 2) + 0; next }
		/^\+/ { if (f ~ prose) printf "%s:%d\t%s\n", f, n, substr($0, 2); n++ }'
}

self_test() {
	local bad good
	# The review's two examples: a maintenance entry with measured utilization must be flagged; the same
	# software behaviour, labelled as a fixture, must pass.
	bad=$'entry\tDeployed 2026-12-20 21:40 UTC: memory 76% requested on the node, 3.1 GiB free; pod ready.'
	good=$'entry\tThe review distinguishes proposed changes from applied ones and checks health after rollout (fixture: a node at 76% requested). disclosure: synthetic'
	if printf '%s\n' "$bad" | scan self-test 2>/dev/null; then
		echo "check-disclosure: self-test: a measured maintenance entry was not flagged" >&2; return 1
	fi
	if ! printf '%s\n' "$good" | scan self-test; then
		echo "check-disclosure: self-test: a labelled fixture was flagged" >&2; return 1
	fi
	if ! printf 'entry\t%s\n' "The work-time limit is 9h; the builder requests 1Gi and is limited to 2560Mi." | scan self-test; then
		echo "check-disclosure: self-test: a configuration default was flagged" >&2; return 1
	fi
	echo "check-disclosure: self-test passed"
}

case "${1:-}" in
	--self-test) self_test ;;
	--msg)
		grep -v '^#' "${2:?--msg FILE}" | awk '{ printf "message:%d\t%s\n", NR, $0 }' | scan "commit message" ;;
	--range)
		range=${2:?--range A..B}
		fail=0
		added_lines "$range" -- | scan "$range" || fail=1
		while read -r c; do
			git log -1 --format=%B "$c" | awk -v c="${c:0:7}" '{ printf "%s:%d\t%s\n", c, NR, $0 }' | scan "message of" || fail=1
		done < <(git rev-list "$range")
		exit "$fail" ;;
	--all)
		git ls-files | grep -E "$prose" | grep -v '^local/' | while read -r f; do
			awk -v f="$f" '{ printf "%s:%d\t%s\n", f, NR, $0 }' "$f"
		done | scan tracked ;;
	"")
		added_lines --cached | scan staged ;;
	*) echo "usage: check-disclosure.sh [--msg FILE | --range A..B | --self-test]" >&2; exit 2 ;;
esac
