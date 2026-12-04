#!/usr/bin/env bash
# Phase 4 forge check: can a two-App setup open a PR from a fork without
# either App being able to write to the upstream repo?
#
# DESIGN §9.1a, D42. Pushes a branch to the fork, checks every refusal, opens
# a PR, labels and comments on it. Leaves the PR open: close it and delete the
# fork branch afterwards.
#
# Usage: check-github-builder-forge.sh <push-app-id> <push-key.pem> <pr-app-id> <pr-key.pem>
# Env:   UPSTREAM=<owner>/<scratch-repo>  FORK_OWNER=<forks-org>  (both required)
set -uo pipefail
PUSH_ID=$1 PUSH_KEY=$2 PR_ID=$3 PR_KEY=$4
UPSTREAM=${UPSTREAM:?set UPSTREAM=<owner>/<scratch-repo>}
FORK_OWNER=${FORK_OWNER:?set FORK_OWNER=<forks-org>}
REPO=${UPSTREAM#*/}
API=https://api.github.com
BRANCH=familiar/build-test-$(date -u +%s)
WORK=$(mktemp -d)
pass=0 fail=0
ok()  { echo "PASS  $*"; pass=$((pass+1)); }
bad() { echo "FAIL  $*"; fail=$((fail+1)); }

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
jwt() { # app-id key
  local now h p
  now=$(date -u +%s)
  h=$(printf '{"alg":"RS256","typ":"JWT"}' | b64url)
  p=$(printf '{"iat":%d,"exp":%d,"iss":"%s"}' $((now-60)) $((now+540)) "$1" | b64url)
  printf '%s.%s.%s' "$h" "$p" "$(printf '%s.%s' "$h" "$p" | openssl dgst -sha256 -sign "$2" | b64url)"
}
inst_token() { # app-id key owner
  local j id
  j=$(jwt "$1" "$2")
  id=$(curl -fsS -H "Authorization: Bearer $j" "$API/app/installations" | python3 -I -c "import json,sys;print(next(i['id'] for i in json.load(sys.stdin) if i['account']['login'].lower()==sys.argv[1].lower()))" "$3") || return 1
  curl -fsS -X POST -H "Authorization: Bearer $j" "$API/app/installations/$id/access_tokens" | python3 -I -c "import json,sys;print(json.load(sys.stdin)['token'])"
}
gh_api() { local t=$1; shift; curl -sS -o "$WORK/out.json" -w '%{http_code}' -H "Authorization: Bearer $t" -H 'Accept: application/vnd.github+json' "$@"; }

PUSH_T=$(inst_token "$PUSH_ID" "$PUSH_KEY" "$FORK_OWNER") || { echo "push App: no installation on $FORK_OWNER"; exit 2; }
PR_T=$(inst_token "$PR_ID" "$PR_KEY" "${UPSTREAM%%/*}") || { echo "PR App: no installation on ${UPSTREAM%%/*}"; exit 2; }
inst_token "$PUSH_ID" "$PUSH_KEY" "${UPSTREAM%%/*}" >/dev/null 2>&1 && bad "push App is installed on ${UPSTREAM%%/*}" || ok "push App has no installation on ${UPSTREAM%%/*}"

# 1. push App pushes a branch to the fork
git clone -q "https://x-access-token:$PUSH_T@github.com/$FORK_OWNER/$REPO.git" "$WORK/fork" || { echo "cannot clone fork $FORK_OWNER/$REPO"; exit 2; }
cd "$WORK/fork" || exit 2
git checkout -q -b "$BRANCH"
git -c user.name=x -c user.email=x@invalid commit -q --allow-empty -m "builder fork test"
git push -q origin "$BRANCH" 2>/dev/null && ok "push App pushed $BRANCH to the fork" || bad "push App could not push to the fork"

# 2. push App token cannot push to upstream
git push -q "https://x-access-token:$PUSH_T@github.com/$UPSTREAM.git" "HEAD:refs/heads/$BRANCH" 2>/dev/null && bad "push App pushed to UPSTREAM" || ok "push App refused on upstream"

# 3. PR App token cannot push to upstream (contents: read)
git push -q "https://x-access-token:$PR_T@github.com/$UPSTREAM.git" "HEAD:refs/heads/$BRANCH" 2>/dev/null && bad "PR App pushed to UPSTREAM" || ok "PR App refused push on upstream"
cd /;

# 4. PR App opens a cross-repo PR from the fork branch
code=$(gh_api "$PR_T" -X POST "$API/repos/$UPSTREAM/pulls" -d "{\"title\":\"builder fork test (close me)\",\"head\":\"$FORK_OWNER:$BRANCH\",\"base\":\"main\",\"maintainer_can_modify\":false,\"body\":\"Phase 4 forge check. Safe to close.\"}")
if [ "$code" = 201 ]; then
  num=$(python3 -I -c "import json,sys;print(json.load(open(sys.argv[1]))['number'])" "$WORK/out.json")
  ok "PR App opened PR #$num from $FORK_OWNER:$BRANCH"
  # 5. PR App can label and comment
  [ "$(gh_api "$PR_T" -X POST "$API/repos/$UPSTREAM/issues/$num/labels" -d '{"labels":["build-pr-open"]}')" = 200 ] && ok "PR App labelled #$num" || bad "PR App could not label #$num"
  [ "$(gh_api "$PR_T" -X POST "$API/repos/$UPSTREAM/issues/$num/comments" -d '{"body":"comment test"}')" = 201 ] && ok "PR App commented on #$num" || bad "PR App could not comment"
  echo "INFO  CI should show the run as skipped until the owner adds ci-approved. Then close PR #$num."
else
  bad "PR App could not open the PR: HTTP $code $(head -c 300 "$WORK/out.json")"
fi
echo "INFO  fork branch $BRANCH left on $FORK_OWNER/$REPO for inspection"
echo "summary: $pass passed, $fail failed"
rm -rf "$WORK"
