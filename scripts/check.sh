#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# check.sh: the regression harness (M0.4). Runs every fixture test the
# repository has, offline: the Go modules, the design spikes, the Python unit
# tests, and the private-data check. Cluster tests (deploy/v2/tests) are manual.
# Usage: scripts/check.sh [-race]
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
race=()
[ "${1:-}" = "-race" ] && race=(-race)
fail=0
step() { printf '\n== %s\n' "$*"; }

for m in tools model-gate frontdoor controlplane e2e; do
	step "go: $m"
	(cd "$m" && go vet ./... && go test -count=1 "${race[@]}" ./...) || fail=1
done
step "dependency boundary: credential-holding modules have no third-party modules"
for m in tools model-gate frontdoor; do
	n=$(cd "$m" && GOWORK=off go list -m all | wc -l | tr -d ' ')
	if [ "$n" != "1" ]; then
		echo "  $m depends on third-party modules:" >&2
		(cd "$m" && GOWORK=off go list -m all | tail -n +2 | sed 's/^/    /') >&2
		fail=1
	else
		echo "  $m: none"
	fi
done
# The control plane may hold only the SQLite driver accepted in ADR-0004.
allowed='^(github.com/ncruces/go-sqlite3|github.com/ncruces/go-sqlite3-wasm/v6|github.com/ncruces/julianday|golang.org/x/sys) '
# Modules actually compiled into the control plane's packages and tests (the
# full module graph also lists the driver's own test/tool requirements).
extra=$(cd controlplane && GOWORK=off go list -deps -test -f '{{with .Module}}{{if not .Main}}{{.Path}} {{end}}{{end}}' ./... | sort -u | grep -Ev "$allowed" || true)
if [ -n "$extra" ]; then
	echo "  controlplane has modules outside the ADR-0004 allowlist:" >&2
	echo "$extra" | sed 's/^/    /' >&2
	fail=1
else
	echo "  controlplane: SQLite driver set only"
fi
for s in spikes/e02-policy spikes/e05-storage spikes/e03-exec spikes/e07-rightsizing spikes/e01-runtime; do
	step "spike: $s"
	(cd "$s" && GOWORK=off go vet ./... && GOWORK=off go test -count=1 "${race[@]}" ./...) || fail=1
done
step "front door: live-event reconnect, composer (node)"
if command -v node >/dev/null; then
	node controlplane/internal/api/app/stream_test.mjs controlplane/internal/api/app/app.js >/dev/null || { echo "stream_test failed"; fail=1; }
	node controlplane/internal/api/app/composer_test.mjs controlplane/internal/api/app/app.js >/dev/null || { echo "composer_test failed"; fail=1; }
	node controlplane/internal/api/app/spend_test.mjs controlplane/internal/api/app/app.js >/dev/null || { echo "spend_test failed"; fail=1; }
else
	echo "node not found: the front-door test can't run"; fail=1
fi
step "python unit tests"
for f in deploy/v2/familiar/argus/argus_test.py deploy/base/log-keeper/log_keeper_test.py \
	deploy/v2/familiar/hermes/memory_auditor_test.py deploy/v2/familiar/hermes/memory_pending_test.py; do
	(cd "$(dirname "$f")" && python3 -I "$(basename "$f")") || fail=1
done
step "worker (python 3.13, hash-locked deps)"
wv=$(mktemp -d)
if command -v uv >/dev/null 2>&1; then
	uv venv -q --python 3.13 "$wv" && uv pip sync -q --python "$wv/bin/python" --require-hashes worker/requirements.lock || fail=1
else
	python3 -m venv "$wv" && "$wv/bin/pip" install -q --require-hashes --no-deps -r worker/requirements.lock || fail=1
fi
(cd worker && "$wv/bin/python" -I -m unittest discover -s tests -t . >/dev/null 2>&1) || { echo "worker tests failed"; fail=1; }
rm -rf "$wv"
step "private-data check (denylist if present, else local/ untracked only)"
scripts/check-private.sh --all || fail=1
step "disclosure check (AGENTS.md): live-site evidence in prose"
scripts/check-disclosure.sh --self-test || fail=1
# Every tracked prose file, every run; the range check below adds the pushed commits' messages.
scripts/check-disclosure.sh --all || fail=1
if [ -n "${DISCLOSURE_RANGE:-}" ]; then
	if git cat-file -e "${DISCLOSURE_RANGE%%..*}^{commit}" 2>/dev/null; then
		scripts/check-disclosure.sh --range "$DISCLOSURE_RANGE" || fail=1
	else # a rewritten history: the push's old base no longer exists
		echo "  the range's base isn't in this history (rewritten?); checking the last commit only"
		scripts/check-disclosure.sh --range "HEAD~1..HEAD" || fail=1
	fi
fi

if [ "$fail" -ne 0 ]; then
	printf '\ncheck: FAILED\n' >&2
	exit 1
fi
printf '\ncheck: all passed\n'
