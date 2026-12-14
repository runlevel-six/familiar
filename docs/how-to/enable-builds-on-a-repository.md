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
| `toolchain` | `go` or `kustomize`: the builder image family and the default checks |

## 2. Grant the project the build actions

A grant for the project, covering the repository:

```json
{"id": "g-weather-build", "project": "weather-station", "responsibility": "*", "authority": "A1",
 "actions": ["model.invoke", "forge.fetch", "forge.push"], "resources": ["model:*", "repo:weather-station"]}
```

## 3. Check the policy before merging

Add a scenario for the new repository to your scenarios file, then run:

```sh
(cd controlplane && go run ./cmd/policy-check -policy <your>/policy.json -scenarios <your>/policy-scenarios.json)
```

It uses the control plane's own engine, so a policy that passes here loads there. An invalid policy is refused at
load, and the control plane keeps the previous one.

## 4. Merge and check

Once your overlay is applied, the control plane activates the policy without a restart. In the front door, open
**Builds: code changes** → **Start a build**: the repository is listed, with its default checks.

See also: [ADR-0014](../v3/decisions/0014-delegated-engineering.md), and the
[control-plane reference](../reference/control-plane.md#builds-m3-adr-0014).
