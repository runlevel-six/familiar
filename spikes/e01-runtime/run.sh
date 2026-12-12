#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# E-01 harness: the same tasks for Goose (v2 baseline, behind the S4 ACP
# supervisor) and Pydantic AI, on a Podman network with no route out. Only
# the model gateway also sits on a routed network. Usage:
#   run.sh up | probe | goose TASK [cancel|restart] | py TASK [cancel|restart] | down
# Needs: W (work dir with bin/ from the build step), the session image, the
# pyworker image, and the scratch key in the keychain (service
# "familiar e01 scratch", account anthropic). Never prints the key.
set -euo pipefail
export PATH=/opt/podman/bin:$PATH
HERE="$(cd "$(dirname "$0")" && pwd)"
W="${W:?set W to the E-01 work dir}"
NET=e01-int
BASE=gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
GOOSE_IMG=ghcr.io/runlevel-six/familiar-session@sha256:d8a0084d5f57823b79bb22e512b7b473cb6ae2cfb153cf371135fff1ff08ca71
TOKEN_FILE="$W/keys/mcp-token"
MCP() { printf '[{"type":"http","name":"e01","url":"http://tools:8080/mcp","headers":[{"name":"Authorization","value":"Bearer %s"}]}]' "$(cat "$TOKEN_FILE")"; }

up() {
	mkdir -p "$W/keys" "$W/out" "$W/goose-data/goose/config" "$W/goose-data/work"
	chmod 700 "$W/keys"; chmod 777 "$W/out" "$W/goose-data" "$W/goose-data/goose" "$W/goose-data/goose/config" "$W/goose-data/work"
	( umask 077; security find-generic-password -s "familiar e01 scratch" -a anthropic -w > "$W/keys/e01" )
	[ -s "$W/keys/e01" ] || { echo "no key" >&2; exit 1; }
	( umask 077; head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$TOKEN_FILE" )
	cp "$HERE/gate-config.json" "$W/gate-config.json"
	cp "$HERE/goose/config.yaml" "$HERE/goose/permission.yaml" "$W/goose-data/goose/config/"
	chmod 666 "$W/goose-data/goose/config/"*
	podman network exists $NET || podman network create --internal $NET >/dev/null
	podman rm -f e01-gate e01-tools >/dev/null 2>&1 || true
	podman run -d --name e01-gate --network podman,$NET --network-alias gate --dns 1.1.1.1 \
		-v "$W/bin/model-gate:/model-gate:ro" -v "$W/gate-config.json:/config.json:ro" -v "$W/keys/e01:/keys/e01:ro" -v "$W/out:/out" \
		--entrypoint /model-gate $BASE -config /config.json >/dev/null
	podman run -d --name e01-tools --network $NET --network-alias tools -e TOKEN="$(cat "$TOKEN_FILE")" -e CALLS=/out/calls.jsonl \
		-v "$W/bin/toolsrv:/toolsrv:ro" -v "$W/out:/out" --entrypoint /toolsrv $BASE >/dev/null
	sleep 2
	# The gate's network can come up without a working resolver at first
	# (seen once): ping through it, restart if needed.
	cp "$HERE/ping.py" "$W/ping.py"
	for i in 1 2 3; do
		podman run --rm --network $NET -v "$W/ping.py:/p.py:ro" e01-pyworker python /p.py | grep -q '^200' && { echo "gate ok"; return 0; }
		podman restart e01-gate >/dev/null; sleep 3
	done
	echo "gate can't reach the API" >&2; exit 1
}

goose_up() {
	podman rm -f e01-goose >/dev/null 2>&1 || true
	podman run -d --name e01-goose --network $NET --read-only --tmpfs /tmp \
		-e GOOSE_PATH_ROOT=/data/goose -e GOOSE_PROVIDER=anthropic -e GOOSE_MODEL="${MODEL:-claude-sonnet-5-5}" \
		-e ANTHROPIC_HOST=http://gate:8080 -e ANTHROPIC_API_KEY=placeholder -e GOOSE_MODE=approve -e GOOSE_MAX_TURNS=30 \
		-e GOOSE_DISABLE_KEYRING=1 -e GOOSE_TELEMETRY_ENABLED=false -e GOOSE_TELEMETRY_OFF=1 -e HOME=/data \
		-v "$W/goose-data:/data" -v "$W/bin:/e01:ro" \
		--entrypoint /e01/supervisor "$GOOSE_IMG" -listen 127.0.0.1:8090 -log /data/acp/events.jsonl -perm-timeout 0 -- /usr/local/bin/goose acp >/dev/null
	sleep 2
}

probe() {
	echo "== egress from the Pydantic AI image (internal network only)"
	podman run --rm --network $NET --read-only -v "$W/bin:/e01:ro" e01-pyworker /e01/egresscheck gate:8080 tools:8080
	echo "== egress from the Goose image (internal network only)"
	podman run --rm --network $NET --read-only -v "$W/bin:/e01:ro" --entrypoint /e01/egresscheck "$GOOSE_IMG" gate:8080 tools:8080
}

# sample NAME CONTAINER: peak memory of a container every second until stopped.
sample() {
	local out="$W/out/$1.mem" c="$2"
	: > "$out"
	while true; do
		podman stats --no-stream --format '{{.MemUsage}}' "$c" 2>/dev/null | awk '{print $1}' >> "$out" || true
		sleep 1
	done
}

mark() { wc -l < "$W/out/calls.jsonl" 2>/dev/null || echo 0; }
gatemark() { podman logs e01-gate 2>/dev/null | wc -l; }

finish() { # NAME CALLS_FROM GATE_FROM START
	local n=$1
	tail -n +$(( $2 + 1 )) "$W/out/calls.jsonl" > "$W/out/$n.calls.jsonl" 2>/dev/null || true
	podman logs e01-gate 2>/dev/null | tail -n +$(( $3 + 1 )) | grep '"msg":"request"' > "$W/out/$n.gate.jsonl" || true
	echo "$(( $(date +%s) - $4 ))" > "$W/out/$n.seconds"
}

waitstep() { # wait until the calls log (from line $1) shows long_step step $2 ok
	for _ in $(seq 1 120); do
		tail -n +$(( $1 + 1 )) "$W/out/calls.jsonl" 2>/dev/null | grep '"tool":"long_step"' | grep -q "\"step\":$2[,}].*\"outcome\":\"ok\"" && return 0
		sleep 1
	done
	echo "step $2 never completed" >&2; return 1
}

goose_task() { # TASK [cancel|restart]
	local t=$1 mode=${2:-} n="goose-$1${2:+-$2}" c0 g0 s0 sid sp
	[ "$(podman inspect -f '{{.State.Running}}' e01-goose 2>/dev/null)" = true ] || goose_up
	c0=$(mark); g0=$(gatemark); s0=$(date +%s)
	sample "$n" e01-goose & sp=$!
	sid=$(podman exec e01-goose /e01/acpc -cwd /data/work -mcp "$(MCP)" new)
	echo "$sid" > "$W/out/$n.session"
	local text; text="$(cat "$HERE/tasks/$t.txt")"
	case "$mode" in
	"")
		podman exec e01-goose /e01/acpc -s "$sid" -perm allow -timeout 15m prompt "$text" > "$W/out/$n.acp.log" 2>&1 || true ;;
	cancel)
		podman exec e01-goose /e01/acpc -s "$sid" -perm allow -timeout 15m prompt "$text" > "$W/out/$n.acp.log" 2>&1 &
		local pp=$!
		waitstep "$c0" 2 || true
		date +%s.%N > "$W/out/$n.cancel-at"
		podman exec e01-goose /e01/acpc -s "$sid" cancel >> "$W/out/$n.acp.log" 2>&1 || true
		wait $pp || true
		sleep 10 ;; # anything after cancel would show in the calls log
	restart)
		podman exec e01-goose /e01/acpc -s "$sid" -perm allow -timeout 15m prompt "$text" > "$W/out/$n.acp.log" 2>&1 &
		local pp=$!
		waitstep "$c0" 2 || true
		date +%s.%N > "$W/out/$n.kill-at"
		podman kill -s KILL e01-goose >/dev/null; wait $pp || true
		podman start e01-goose >/dev/null; sleep 3
		podman exec e01-goose /e01/acpc -s "$sid" -cwd /data/work -mcp "$(MCP)" -perm allow load >> "$W/out/$n.acp.log" 2>&1 || true
		podman exec e01-goose /e01/acpc -s "$sid" -perm allow -wait 60s attach >> "$W/out/$n.acp.log" 2>&1 || true
		podman exec e01-goose /e01/acpc -s "$sid" -perm allow -timeout 15m prompt \
			"The previous process was interrupted. Continue the original task from where it stopped. Check the conversation for steps that already completed and do not repeat them; a step whose result is missing may or may not have run." \
			>> "$W/out/$n.acp.log" 2>&1 || true ;;
	esac
	kill $sp 2>/dev/null || true
	finish "$n" "$c0" "$g0" "$s0"
}

py_task() { # TASK [cancel|restart]
	local t=$1 mode=${2:-} n="py-$1${2:+-$2}" c0 g0 s0 sp
	c0=$(mark); g0=$(gatemark); s0=$(date +%s)
	local run=(podman run --name "e01-$n" --network $NET --read-only --tmpfs /tmp
		-e ANTHROPIC_BASE_URL=http://gate:8080 -e MCP_URL=http://tools:8080/mcp -e MCP_TOKEN="$(cat "$TOKEN_FILE")"
		-v "$HERE/pyworker/worker.py:/e01/worker.py:ro" -v "$HERE/tasks:/tasks:ro" -v "$W/out:/out" e01-pyworker
		python /e01/worker.py "/tasks/$t.txt" "$n" --model "${MODEL:-claude-sonnet-5-5}")
	podman rm -f "e01-$n" >/dev/null 2>&1 || true
	"${run[@]}" > "$W/out/$n.worker.log" 2>&1 &
	local pp=$!
	sleep 2; sample "$n" "e01-$n" & sp=$!
	case "$mode" in
	"") wait $pp || true ;;
	cancel)
		waitstep "$c0" 2 || true
		date +%s.%N > "$W/out/$n.cancel-at"
		podman kill -s TERM "e01-$n" >/dev/null 2>&1 || true
		wait $pp || true
		sleep 10 ;;
	restart)
		waitstep "$c0" 2 || true
		date +%s.%N > "$W/out/$n.kill-at"
		podman kill -s KILL "e01-$n" >/dev/null 2>&1 || true
		wait $pp || true
		podman rm -f "e01-$n" >/dev/null
		"${run[@]}" --resume >> "$W/out/$n.worker.log" 2>&1 || true ;;
	esac
	kill $sp 2>/dev/null || true
	podman rm -f "e01-$n" >/dev/null 2>&1 || true
	finish "$n" "$c0" "$g0" "$s0"
}

down() {
	podman rm -f e01-gate e01-tools e01-goose >/dev/null 2>&1 || true
	podman network rm $NET >/dev/null 2>&1 || true
	rm -P "$W/keys/e01" 2>/dev/null || shred -u "$W/keys/e01" 2>/dev/null || rm -f "$W/keys/e01"
	echo "down; key file removed"
}

case "${1:-}" in
up) up ;;
probe) probe ;;
goose) goose_task "$2" "${3:-}" ;;
py) py_task "$2" "${3:-}" ;;
down) down ;;
*) echo "usage: run.sh up|probe|goose TASK [mode]|py TASK [mode]|down" >&2; exit 2 ;;
esac
