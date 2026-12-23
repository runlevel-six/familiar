# Write your first policy

*How-to: start from the starter policy, make it yours, check it, then grow it one feature at a time. Part of
[deploying familiar](deploy-familiar.md) (step 4).*

The policy is the owner's rulebook ([ADR-0002](../decisions/0002-application-policy-backend.md)). Every call a
worker or broker makes is decided against it: allow, deny, require your approval, or defer. The control plane reads
it from the `familiar-policy` ConfigMap (key `policy.json`). Anything it doesn't allow is denied.

## 1. Copy the starter

[deploy/examples/policy.json](../../deploy/examples/policy.json) is a small, working policy, and a test keeps it
valid (`TestStarterPolicy`). Copy it into your overlay. It gives you:

- **Conversations** in a project called `home`: the model, plus web search and page reads for shareable work.
- **Reading the site** in `home`: the inventory, the resource history and two read brokers (`cluster-read`,
  `metrics-query`).
- **Builds** on one public GitHub repository, `example-app`, in its own project, with web research for that project's
  shareable conversations.
- **A weekly review** of resource use, written but **suspended** (`"suspended": true`) until you turn it on.

## 2. Make it yours

1. **Rename the projects.** A project is a grouping of work, such as `home` or one per app. Grants belong to
   projects, so a conversation or build in one project can't use another's grants. Web research is a grant too: a
   project without `research.search` and `research.fetch` can't search, even in a shareable conversation.
2. **Point `example-app` at your repository**, or delete the repository, its grant and its project if you don't
   want builds yet. `upstream` is `github:<owner>/<name>`. `context_class` is `public` for a public repository.
3. **Check the models.** `models` lists each class (`opus`) and its exact versions, oldest first; a grant's
   `model-class:opus` stands for exactly those. New work uses the first until you choose another in the front door.
   Your gateway must offer and price every version listed ([ADR-0026](../decisions/0026-model-classes.md)).
4. **Bump `version`** on every edit. The active version is shown with a digest of the content, so you can always
   tell which policy decided a call.

## 3. Check it before it goes live

Validate the file with the control plane's own engine:

```sh
cd controlplane
go run ./cmd/policy-check -policy /path/to/policy.json
```

It prints `valid` and the projects it found, or the first error. Add `-scenarios scenarios.json` to also assert
outcomes for requests you care about (format in `cmd/policy-check`).

A policy that doesn't validate leaves **no** policy active, and every call is denied until a valid one loads. So
check before you apply.

## How the pieces fit

| Section | What it does |
|---|---|
| `templates` | What each kind of execution may ever do. `tmpl-reasoning` is for conversations and reviews, `tmpl-builder` for builds. A builder can't read the site, whatever its grants say |
| `grants` | Who may do what, on which resources: a project, the actions, the resources and an authority (`A0` observe, `A1` prepare, `A2` act on an exact effect you approve, `A3` act within a standing grant) |
| `destinations` | Where data may go, each with the highest class it may receive. A call to a destination whose ceiling is below the context's class is denied |
| `rules` | Conditions on top of grants. Precedence: deny, then defer, then require approval, then allow |
| `repos` | The repositories builds may work on |
| `responsibilities` | Recurring work: every period (`every`, `offset`) or on an alert (`on_alert`), each with a budget and a deadline |
| `data.admission` | When heavy work (builds) may start: the node's requested and used memory, and how fresh the metrics are |

Data classes, from lowest to highest: `public`, `internal-shareable`, `internal-private`, `confidential`,
`restricted`. A conversation's class only rises. That's why, in the starter, a private conversation can use the
model (ceiling `internal-private`) but can't search the web (ceiling `internal-shareable`): to search, it asks you to
release a brief.

## Growing it

Add one thing at a time, check it, then apply it.

- **A newer model version:** add it to the gateway's price list and its role's `models` first, then to the end of
  its class here, with an `about` line saying what you should know before switching. The front door then offers it;
  nothing uses it until you say so. Restart the gateway after changing its configuration.
- **More read brokers:** add `tool:vuln-read/*` or `tool:ceph-health/*` to the site grant, once those brokers run.
- **Builds on a private GitHub repository:** list it with `"private": true` and `"context_class": "internal-private"`,
  and add the destination `{"id": "forge:github-private", "kind": "forge", "max_class": "internal-private",
  "enabled": true}`. The forge broker refuses a repository marked private that GitHub says is public. Builds of
  non-public data get only Go modules the public mirror already has.
- **Deploy repositories** (kustomize, on Gitea): list them with `"upstream": "gitea:<owner>/<name>"`, `"toolchain":
  "kustomize"` and the destination `forge:gitea`, and link an app's repository to its deploy repository with
  `deploy_repo`. See [write an app's profile](write-an-app-profile.md) and
  [make an app deployable](make-an-app-deployable.md).
- **Turn on the weekly review:** set `"suspended": false`. It runs once a period, in its own budget, and only reports.
- **Alert-triggered investigations:** a responsibility with `on_alert` (severities, a cooldown per alert and a daily
  cap) instead of `every`.

The [control-plane reference](../reference/control-plane.md) covers how decisions are made and audited. Every
decision names the rule or grant behind it, so the audit trail tells you why something was refused.
