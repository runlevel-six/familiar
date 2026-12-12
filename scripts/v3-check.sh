#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# v3-check.sh: the regression harness (v3 M0.4). Runs every fixture test the
# repository has, offline: the v2 modules, the v3 spikes, the Python unit
# tests, and the private-data check. Cluster tests (deploy/tests) are manual.
# Usage: scripts/v3-check.sh [-race]
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
race=()
[ "${1:-}" = "-race" ] && race=(-race)
fail=0
step() { printf '\n== %s\n' "$*"; }

for m in tools model-gate frontdoor controlplane; do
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
step "python unit tests"
for f in deploy/familiar/argus/argus_test.py deploy/familiar/log-keeper/log_keeper_test.py \
	deploy/familiar/hermes/memory_auditor_test.py deploy/familiar/hermes/memory_pending_test.py; do
	(cd "$(dirname "$f")" && python3 -I "$(basename "$f")") || fail=1
done
step "private-data check (denylist if present, else local/ untracked only)"
scripts/check-private.sh --all || fail=1

if [ "$fail" -ne 0 ]; then
	printf '\nv3-check: FAILED\n' >&2
	exit 1
fi
printf '\nv3-check: all passed\n'
