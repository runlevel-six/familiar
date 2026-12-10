# drafts reference

Design documents the designer saves and the owner publishes ([design §9.4a](../DESIGN.md), D49).
Source: [`tools/cmd/drafts`](../../tools/cmd/drafts).
Manifest: [`deploy/familiar/52-drafts.yaml`](../../deploy/familiar/52-drafts.yaml).

## How it's used

1. [JETHRO](jethro.md) saves a design with `save_draft` and replies in Matrix
   with a link. The document never goes into the chat.
2. The owner opens the link: the draft is shown rendered, as source, or as a
   diff between versions, with Copy and Download.
3. **Open PR** commits that version as `docs/designs/<name>.md` on a
   `familiar/design-<name>` branch of the builder's fork, and opens a PR on the
   repository. Clicking it again for a later version updates the same PR.
4. The owner reviews and merges on GitHub, then opens the issue with
   `Design: docs/designs/<name>.md` and adds `build-approved`.

**The designer can't publish.** Open PR exists only on the web side, behind the owner.

## The public-doc gate (denylist)

Before Open PR publishes a version, it's checked against the site's denylist:
the same terms and the same matching as `scripts/check-private.sh` (`grep -i -w
-F`: any case, whole words, fixed strings). The page shows the result: clear, or
each term with the line it's on. **Open PR refuses a version with any hit**, and
refuses everything while the denylist is configured but can't be read
(`DENYLIST_FILE`, mounted from the Secret `drafts-denylist`, key `denylist`).
Without `DENYLIST_FILE` the page says the version wasn't checked.

Design sessions (M6 milestone 2) save drafts here as JETHRO does; the
private-reads warning covers every read through repo-read, whoever made it.

## Two sides, two ports

| Side | Port | Who can reach it | What it does |
|---|---|---|---|
| MCP | 8080 | `familiar/role: designer` (and Prometheus, for `/metrics`) | `save_draft`, `list_drafts`, `read_draft` |
| Web | 8081 | The ingress controller only (Traefik's own provider, class `traefik`). Authelia is in front through a forwardAuth Middleware, at a site host: two-factor, the owner only | Pages, raw download, Open PR |

Every web request must carry `Remote-User` equal to `OWNER_USER`, or it gets
403 and counts toward `DraftsWebDenied`. Two exceptions are answered before that
check and not counted:
- **`GET /healthz`** returns `ok`, for a dashboard's health probe. The author's
  site lets only Scryglass's pod reach the web port, with a Cilium HTTP rule for
  `GET /healthz` alone. Cilium's proxy drops anything else from it before
  drafts sees it.
- **The paths Authelia bypasses on every host** (icons, manifests) return 404.

## Tools

| Tool | Arguments | |
|---|---|---|
| `save_draft` | `repository`, `name`, `markdown`, `final` (default true), `note` | Saves a new version. `name` becomes `docs/designs/<name>.md`: lower case letters, digits and hyphens. A long document is sent in parts with `final=false`, then the last with `final=true`; the parts are joined exactly. Content identical to the latest version makes no new version. Returns the page link |
| `list_drafts` | | Every draft: versions, last save, link, PR |
| `read_draft` | `repository`, `name`, `version` | The text of a version, to keep working on it |

**Limits:** 512 KiB a version, 100 versions a draft (the oldest are dropped),
and 300 drafts.

## Open PR

**Allowed when:**
- the repository has a design route: the builder's repositories, read from the dispatcher's config;
- it isn't private (private repositories come later, D49);
- the version is the latest;
- the request carries the owner's user, this site's `Origin`, and an anti-forgery token tied to the user, the draft and the version.

**When JETHRO read private repositories in the last 24 hours** (from repo-read's
`/private-reads`), or when that can't be checked, the page lists them and
requires a confirmation box before it will publish.

**What the page shows first:** the last PR opened from the draft and its state
on GitHub (open, merged or closed), and whether this version is identical to
the document on the default branch, differs from it, or isn't there yet. The
button reads *Update the open PR* while one is open, and *Open a new PR* once
the last one is merged or closed.

**What happens:**
1. drafts signs a design token ([`internal/designtoken`](../../tools/internal/designtoken)) naming the fork, the path, the branch and the content's SHA-256, valid for 5 minutes.
2. forge-broker's `/design` commits the file on top of the fork's default branch as the push App, which GitHub signs (see [forge-broker](forge-broker.md#design-documents)).
3. drafts opens the PR with the PR App (`maintainer_can_modify: false`, D42), or finds the open one for that branch.
4. The browser is redirected to the PR.

## Safety of the pages

The drafts are agent-written text, shown on the owner's domain next to the
Authelia session, so none of it is ever interpreted as HTML:
- **Source and diff** views are escaped text.
- **The rendered view** builds HTML from a small Markdown subset (headings,
  paragraphs, lists, quotes, fenced code, tables, rules, inline code, emphasis,
  links) and escapes every piece of text. Raw HTML in a draft is shown as text.
  Links are kept only for `http` and `https`.
- **Content Security Policy:** `default-src 'none'`, with scripts and styles
  only from the site itself (one script, for the Copy button). Also
  `frame-ancestors 'none'`, `nosniff` and `no-store`.
- **Downloads** are `text/plain` attachments.

The tests feed it `<script>`, event handlers, `javascript:` and `data:` links,
and HTML inside code, tables, quotes and lists, and check that no tag but the
renderer's own appears.

## Configuration

| Variable | Default | |
|---|---|---|
| `LISTEN_MCP`, `LISTEN_WEB` | `:8080`, `:8081` | |
| `PUBLIC_URL` | | Site overlay. The page links JETHRO sends, and the `Origin` check |
| `OWNER_USER` | | Site overlay. The owner's Authelia user |
| `GITHUB_PR_APP_ID`, `GITHUB_PR_APP_KEY_FILE` | | The PR App, as the dispatcher uses (Secret `dispatcher-github`) |
| `DESIGN_TOKEN_KEY_FILE` | `/secrets/design-token-key/key` | Secret `design-token-key`, shared with forge-broker |
| `ROUTES_FILE` | `/config/dispatcher/config.json` | The dispatcher's ConfigMap: `repos[].upstream` and `fork_owner` |
| `DATA_DIR` | `/data` | PVC `drafts-data`, 1 GiB |
| `BROKER_URL`, `REPO_READ_URL`, `GITHUB_API` | in-cluster services, `api.github.com` | |

## Access

| Direction | Allowed |
|---|---|
| In | The designer on 8080; Traefik on 8081; Prometheus on 8080; a site's dashboard probe on 8081, `GET /healthz` only (overlay) |
| Out | forge-broker on 8090, repo-read on 8080, and `api.github.com` on 443, and DNS for those names only |

## Metrics and alerts

| Metric | |
|---|---|
| `drafts_saved_total` | Versions saved |
| `drafts_prs_total{outcome}` | Open PR attempts: `opened`, `failed`, `refused` |
| `drafts_web_denied_total` | Web requests without the owner's user |

**Alerts:**
- `DraftsDown` (warning);
- `DraftsOpenPRFailed` (info);
- `DraftsWebDenied` (warning): someone reached the web side without the owner's Authelia user, or Authelia stopped sending it.

All three are hidden from GIDEON's `firing_alerts`.
