# Write an app's profile

An app's profile says how it ships: how it releases, how its schema changes reach its database, what to change
to deploy a new version, and what to watch afterwards (ADR-0021 §6). It is a file named `PROFILE.md` at the root
of the app's **deploy repository**, which is private: a profile names deployment details that don't belong in a
public repository.

When an app has none, the first deploy build writes it, in the same pull request as the version change. Read it as
you would the change itself: you can also write one yourself first. **Merging is the approval**: Familiar's builders read the
profile as it is on the deploy repository's default branch. GIDEON proposes changes the same way, for example
after a release goes differently than the profile said.

A profile gives no permission. Every step it describes is still a proposal you approve, under the policy's grants.

## Link the app to its deploy repository

In the policy, the app's repository names its deploy repository:

```json
{"id": "app-a", "project": "app-a", "upstream": "github:owner/app-a", "default_branch": "main",
 "context_class": "public", "toolchain": "go", "deploy_repo": "app-a-deploy"}
```

The deploy repository must be another repository in the policy, with the `kustomize` toolchain. GIDEON's
conversations in the app's project then see both (its `repositories` tool).

## What a profile holds

Plain Markdown, with these sections. Point into the app's own repository for steps that are already public
there and safe to be (a release guide, a changelog convention); keep everything site-specific here.

```markdown
# app-a: how it ships

## Release
- Guide: docs/how-to/cut-a-release.md in the app's repository (or the steps, here).
- Version: semantic. Minor when a database migration is added; patch otherwise.
- A tag `vX.Y.Z` on the default branch publishes the image `ghcr.io/owner/app-a:vX.Y.Z`.
- Release check: `task release:check`.

## Schema
- Kind: explicit | at start-up | none.
- Explicit: `job-app-a-migrate.yaml` (an Argo CD PreSync hook) runs the migration before every sync.
  Bump its image with the others.

## Deploy
- Image references to bump: the server and worker Deployments, the backup CronJob, the migrate hook.
- Health after deploy: the server's readiness, and the sign-in page answering.

## Deploy tier
- Watch (Familiar watches the rollout and reports). Set by the owner; see ADR-0021 §7.
```

The tier itself is the owner's, in the policy: a deploy repository's `watch_app` names the Argo CD application
Familiar watches after a deploy merges (it reads only), and `observe_minutes` how long it must stay healthy.
`deploy_app` is the Deploy tier (ADR-0016), which only the owner grants, app by app.

## How a release goes, step by step

Each step waits for you:

1. A change merges and its checks pass. GIDEON proposes a **release build** on the app's repository, following
   the profile's release steps, with the version it should get.
2. That build's pull request merges and its checks pass. GIDEON proposes the **release tag**; you approve exactly
   that tag on exactly that merge commit, and Familiar creates it (this needs the release App; until there is
   one, you create the tag and mark the step done).
3. Familiar watches the release the tag starts, and reports when it is published.
4. GIDEON proposes a **deploy build** on the deploy repository, following the profile for that version. You
   merge its pull request; Argo CD syncs it, and Familiar watches the rollout (the Watch tier).
