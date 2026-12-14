# forge-broker reference

Phase 4's only path to the forges ([design §9.1a](../DESIGN.md), D41–D45): a
git smart-HTTP proxy for the build Jobs, which hold no forge credential.
Source: [`tools/cmd/forge-broker`](../../../tools/cmd/forge-broker).
Manifest: [`deploy/familiar/40-forge-broker.yaml`](../../../deploy/v2/familiar/40-forge-broker.yaml).

## Requests

`/git/<owner>/<repo>.git/info/refs?service=…` and `/git/<owner>/<repo>.git/git-{upload,receive}-pack`,
with a per-build token as the HTTP Basic password (the build scripts send it
in an `http.extraHeader`, so it never lands in `.git/config`).

The token ([`internal/buildtoken`](../../../tools/internal/buildtoken)) is signed
by the dispatcher with the shared `build-token-key`. It names:
- the build;
- the step;
- the upstream repo (read only);
- the push repo (the fork);
- the one branch (`familiar/build-…`);
- an expiry;
- optionally, the `base` commit.

| Request | Allowed when |
|---|---|
| Read (upload-pack) | the repo is the token's upstream or push repo; any step |
| Push (receive-pack) | the build step, to the push repo, with exactly one ref update, on the token's branch, not a delete (force updates of the build's own branch are fine) |
| Anything else | refused 403 (401 without a token), with the reason in the audit line |

**How each repo is reached:**
- **The upstream** is read anonymously, because the targets are public.
- **The fork** is reached with the push App's installation token (Contents write, installed only on the forks org).
- **Gitea** tokens are refused (D47).

**Pushes are checked before forwarding.** The broker reads the ref-update
pkt-lines at the start of the request (gzip handled), buffered up to
`MAX_PUSH_BYTES`, so nothing reaches the forge until the push is checked.
Shallow and signed pushes are refused.

## Signing (D45)

After a build-step push with a `base` succeeds, the broker:
1. lists the commits from `base` to the branch through the compare API;
2. recreates each one through the Git Data API with the same tree and message, and **no author**, so GitHub fills it in and signs it as `familiar-builder-push[bot]`;
3. force-updates the branch.

It replies to the build pod only after that. Anything but a straight line of
commits from the base is left as pushed, and logged.

## Design documents

`POST /design` (D49) is the drafts service's only operation here: it publishes
one design document when the owner clicks Open PR on the drafts page. The body
is JSON, `{"token": …, "content_base64": …}`. The token
([`internal/designtoken`](../../../tools/internal/designtoken)) is signed with
`design-token-key`, a different key from the build tokens'. It names:
- the upstream repo, and the fork, which must be a GitHub fork of it;
- one path, `docs/designs/<slug>.md`;
- its branch, `familiar/design-<slug>`;
- the SHA-256 of the content;
- an expiry 5 minutes ahead.

**The broker refuses:**
- a bad token (403);
- content that doesn't match the digest (403);
- content that is empty or over 512 KiB (400);
- a fork whose parent isn't the upstream (502).

**What it does, as the push App, through the Git Data API:**
1. Syncs the fork's default branch with upstream (`merge-upstream`), so the PR is
   one file against current upstream. GitHub refuses this for the App when
   upstream's workflows changed (D43); the broker then answers 409 with the
   fork's link, and the owner syncs it by hand.
2. Reads the fork's default branch head.
3. Creates a blob, and a tree that changes only that one path.
4. Creates a commit with no author, which GitHub signs.
5. Moves the branch to the commit, creating it if needed.

**Why the fork's default branch:**
- the commit carries no upstream workflow changes, which the App may not push (D43);
- the PR still shows the one file, as long as the fork's default branch is behind upstream's.

The route returns 404 when `DESIGN_TOKEN_KEY_FILE` isn't set.

## Configuration

| Variable | Default | |
|---|---|---|
| `LISTEN` | `:8090` | git, `/metrics`, `/healthz` |
| `GITHUB_PUSH_APP_ID` | | Site overlay |
| `GITHUB_PUSH_APP_KEY_FILE` | `/secrets/github-push-app/key.pem` | Secret `forge-broker-github` |
| `BUILD_TOKEN_KEY_FILE` | `/secrets/build-token-key/key` | Secret `build-token-key`, shared with the dispatcher |
| `MAX_PUSH_BYTES` | 100 MiB | A push is buffered whole |
| `DESIGN_TOKEN_KEY_FILE` | | Secret `design-token-key`, shared with drafts. Unset turns `/design` off |
| `GITHUB_URL`, `GITHUB_API` | github.com, api.github.com | Tests point these at fakes |

## Access

Ingress:
- the `familiar-build` pods labelled `prefetch`, `builder` or `verify`;
- drafts, for `/design`;
- Prometheus.

Egress: `github.com` and `api.github.com` only.

## Audit, metrics and alerts

One JSON line per request (`"msg":"git"`): build, step, repo, service, ref,
decision, reason, status, bytes and ms. log-keeper keeps the lines under
`/archive/familiar-system/`.

| Metric | |
|---|---|
| `forge_broker_requests_total{step,service,decision}` | Every request |
| `forge_broker_refused_total` | Refusals, not counting 401 credential challenges. Starts at 0 |
| `forge_broker_signed_commits_total`, `forge_broker_sign_errors_total` | Signing |
| `forge_broker_designs_total{outcome}` | Design documents for drafts: `committed`, `refused`, `failed` |

Alerts: `ForgeBrokerDown`, `ForgeBrokerRefused` (a build pod asked for
something its token doesn't allow), `ForgeBrokerSigningFailed`
([Alerts](alerts.md#builder)).
