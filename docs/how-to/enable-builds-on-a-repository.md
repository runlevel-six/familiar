# Enable builds on a repository

*How-to: let GIDEON build code changes on a repository and open pull requests for you to review. Builds never
merge; you do.*

You need: an owner policy (deployed as the `familiar-policy` ConfigMap from your site's overlay), the forge broker's
push and propose roles running, and, for Gitea, the builder bot with write access to the repository.

## 1. Add the repository to the policy

In the policy's `repos` list:

```json
{"id": "weather-station", "project": "weather-station", "upstream": "github:example/weather-station",
 "default_branch": "main", "context_class": "public", "toolchain": "go"}
```

| Field | Meaning |
|---|---|
| `id` | 2–40 lowercase letters, digits and dashes. Builds name it |
| `project` | A project with a grant (step 2) |
| `upstream` | `github:<owner>/<name>` or `gitea:<owner>/<name>` |
| `default_branch` | The base when a build names none |
| `context_class` | What the source is. `public` means the objective and criteria appear in a public PR, so a build on it carries no private context |
| `toolchain` | `go`, `kustomize`, `node` or `python`: the default checks (one builder image has them all) |
| `verify` | Optional: this repository's own default checks, replacing the toolchain's (up to 8 one-line commands). They decide whether a build passes, so cover what matters: the default Go checks don't build an image or test a second language in the same repository |

## 2. Grant the project the build actions

A grant for the project, covering the repository:

```json
{"id": "g-weather-build", "project": "weather-station", "responsibility": "*", "authority": "A1",
 "actions": ["model.invoke", "forge.fetch", "forge.push"], "resources": ["model:*", "repo:weather-station"]}
```

For a new project, also let its shareable conversations search and read the public web. Without this, GIDEON can't
research there whichever privacy you choose; with it, private conversations still can't search (they ask you to
release a brief) and neither can builds:

```json
{"id": "g-weather-research", "project": "weather-station", "responsibility": "*", "authority": "A1",
 "actions": ["research.search", "research.fetch"], "resources": ["search:web", "web:*"]}
```

## 3. Check the policy before merging

Add a scenario for the new repository to your scenarios file, then run:

```sh
(cd controlplane && go run ./cmd/policy-check -policy <your>/policy.json -scenarios <your>/policy-scenarios.json)
```

It uses the control plane's own engine, so a policy that passes here loads there. An invalid policy leaves **none**
active: every call is denied until a valid one loads. So check first.

## Node.js and Python repositories

npm and pip reach their registries only through the in-cluster module proxy
([ADR-0019](../decisions/0019-node-and-python-toolchains.md)). Its `ECOSYSTEMS` setting must list them (`go,npm,pypi`),
and its network policy must allow `registry.npmjs.org`, `pypi.org` and `files.pythonhosted.org`.

- **node:** npm with a committed `package-lock.json` (`npm ci`). Install scripts are off; a build that needs them
  says so in a command (`npm ci --ignore-scripts=false`). Default checks: `npm ci`, then the `typecheck`, `lint`,
  `build` and `test` scripts the repository has.
- **python:** Python 3.13. Commands find the venv at `/work/venv` once it exists. Default checks make it, install
  `requirements.txt` (or the project), then run `python -m pytest`. Give the repository its own `verify` when its
  tests run differently:

  ```json
  "verify": ["python -m venv /work/venv", "pip install -r requirements.txt", "python tests/run_all.py"]
  ```

## Private GitHub repositories

A private repository's code and pull requests are private, so its builds run at `internal-private`. Familiar only
pushes to it, or opens a pull request on it, while GitHub says the repository is private
([ADR-0018](../decisions/0018-private-github-repositories.md)). There is no fork: a private build's
`familiar/` branch goes in the repository itself, and the pull request is opened within it. You need:

1. **A read-only GitHub App** with Contents: read and Metadata: read and nothing else. Install it on the private
   repository. Give both forge roles its ID (`GITHUB_READ_APP_ID`) and key (mounted at
   `/secrets/github-read-app/key.pem`). Without it, the broker refuses private builds.
2. **A private push App**, owned by your account: private, Contents: read and write, no Workflows permission.
   Install it with "Only select repositories" (never "All repositories") on the private repositories meant for
   builds, and add them to the PR App's installation too. Give the push role its ID
   (`GITHUB_PUSH_PRIVATE_APP_ID`) and key (`/secrets/github-push-private-app/key.pem`).
3. **A ruleset on the default branch**: a pull request required, and no bypass for the Apps. On a personal account
   this needs GitHub Pro for private repositories. The broker only ever pushes the build's `familiar/` branch;
   this is the second guard. Also check that the repository's default Actions token is read-only and that it has no
   Actions secrets (ADR-0018 item 3).
4. **A destination** for private GitHub repositories, in the policy's `destinations`:

   ```json
   {"id": "forge:github-private", "kind": "forge", "max_class": "internal-private", "enabled": true}
   ```

5. **The repository entry**, with `"private": true` and the class of its contents:

   ```json
   {"id": "ledger", "project": "ledger", "upstream": "github:example/ledger", "default_branch": "main",
    "context_class": "internal-private", "toolchain": "go", "private": true}
   ```

If you make the repository public later, its builds stop within a minute. Mark it public in the policy (remove
`private`, set `context_class` to `public`) to build on it again.

## 4. Merge and check

Once your overlay is applied, the control plane activates the policy without a restart. In the front door, open
**Builds: code changes** → **Start a build**: the repository is listed, with its default checks.

Each code change is also reviewed for bugs and security problems before it is offered
([ADR-0027](../decisions/0027-review-before-merge.md)); documentation and version bumps aren't. The build's page shows
the findings, and the pull request only how many there were.

See also: [ADR-0014](../decisions/0014-delegated-engineering.md), and the
[control-plane reference](../reference/control-plane.md#builds-m3-adr-0014).
