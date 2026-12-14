# Add a repository to the builder

How to let Phase 4's builder take approved work on one more **public Go**
repository ([design §9.1a](../DESIGN.md)). Private repositories aren't
supported yet (D47). Stormkeep was set up this way on 2026-12-04.

You need:
- the two GitHub Apps and the forks org from D42 (site notes: `local/docs/phase-4-site-notes.md`);
- the admin kubeconfig.

## 1. Check the Go version

The build step is offline (`GOTOOLCHAIN=local`). So the builder image's Go
must be the minor version in the repo's `go.mod`, and its tools must cover
everything the repo's CI checks with.

- `grep '^go ' go.mod`. If no entry under the dispatcher config's `images`
  matches that minor version, build an image for it
  ([builder image](../../../builder/README.md)): change both `golang@sha256`
  digests, push, then add the entry.
- Read the repo's CI workflow. Every check it runs must also run offline in the
  image. If one needs a tool the image lacks, add the tool to the image, or
  leave that check out of `verify`, where GitHub CI still catches it.

## 2. On GitHub (owner)

1. **Fork** the repo into the forks org.
2. **Push App** (forks org → Settings → GitHub Apps → the push App →
   Configure): add the fork to its selected repositories.
3. **PR App** (your Settings → Developer settings → GitHub Apps → the PR App →
   Install App → ⚙ next to your account): add the repo.
4. **Labels** on the repo: `build-approved` and `ci-approved`. The dispatcher
   creates its own state labels as it goes.
5. **CI guard.** GitHub counts an installed App as an insider, so builder PRs
   would run CI unasked. Add this to every job that runs on `pull_request`,
   add `labeled` to its trigger types, and give label events their own
   concurrency group:

   ```yaml
   on:
     pull_request:
       types: [opened, synchronize, reopened, labeled]
   concurrency:
     group: ci-${{ github.ref }}${{ github.event.action == 'labeled' && format('-label-{0}', github.event.label.name) || '' }}
   jobs:
     build:
       if: >-
         github.event_name != 'pull_request' ||
         (github.event.pull_request.user.type != 'Bot' && github.event.action != 'labeled') ||
         (github.event.action == 'labeled' && github.event.label.name == 'ci-approved' &&
          github.event.sender.login == '<owner>')
   ```

   Run the repo's own checks before opening that PR: stormkeep's spelling check
   failed on "labelling". Merge it, then **Sync fork**: the push App can't carry
   the workflow change (D43).

## 3. In the dispatcher config

Add the repo to `repos` in the site overlay's `dispatcher-config`:

```json
{"upstream": "<owner>/<repo>", "fork_owner": "<forks-org>", "verify": "make check && golangci-lint run ./..."}
```

`verify` is what the agent is told to run and what the verify step runs.
Mirror the CI's checks that can run offline.

Then validate the config, apply it, and restart the dispatcher, which reads
its config at start:

```sh
kubectl apply -k local/deploy/familiar
kubectl -n familiar-system rollout restart deploy/dispatcher
kubectl -n familiar-system logs deploy/dispatcher | head -1   # "repos": N
```

## 4. First build

1. Merge a design doc under `docs/designs/`.
2. Open an issue with the line `Design: docs/designs/<name>.md`.
3. Label it `build-approved`.

Watch:
- the issue's comments;
- `kubectl -n familiar-build get jobs`;
- model-gate's `builder` role spend.

Things that went wrong the first time, and are fixed or documented:
- **Prefetch failed:** the Go proxy redirects to `storage.googleapis.com` (D44, allowed).
- **The build was refused at the first model call:** a beta header missing from the gate's builder role. Record them with the Job's exact flags.

## Day to day

- **Review** a builder PR like an outside contribution. Add `ci-approved` to
  run CI. The dispatcher labels the result.
- **To revise it,** comment (only your own comments are read), then add
  `build-fix` (D46).
- **Merge with squash.** The builder's commits are signed by GitHub through
  the broker. If signing ever failed, `ForgeBrokerSigningFailed` says so, and
  the squash commit is signed anyway.
- **When the repo's workflows change,** sync the fork before the next build.
  The dispatcher asks if you forget.
