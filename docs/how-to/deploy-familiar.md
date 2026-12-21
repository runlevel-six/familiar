# Deploy familiar on your cluster

*How-to (draft for 1.0): from the public bases to a running control plane, then the workers, brokers and features
one at a time. Assumes you have checked the [requirements](../../README.md#deploying-it-yourself) and know
kustomize. Every value below is an example; yours stay in a private repository.*

familiar is deployed as a **private overlay** over the public bases in [deploy/base](../../deploy/base/). The overlay
pins images by digest and supplies everything specific to your site: hosts, storage, policy and Secrets. Keep it in
a private Git repository, and apply it with Argo CD (manual sync) or `kubectl apply -k`. Nothing site-specific
belongs in a public repository.

Bring familiar up in stages. Each one works on its own and fails closed without the next: until the policy is valid
every decision is deny; without a worker image no worker starts; without a builder image no build starts.

## 1. Prepare the cluster

1. Install Kata Containers so the cluster has a RuntimeClass named `kata`. [deploy/kata/values.yaml](../../deploy/kata/values.yaml)
   holds kata-deploy Helm values with every image pinned by digest.
2. Check that Cilium enforces CiliumNetworkPolicies with FQDN rules (`toFQDNs` needs Cilium's DNS proxy).
3. Choose the node familiar runs on and make two host directories for the control plane, owned by UID 65532,
   mode 0700: one for the database, one for the restore witness. Keep them separate, and **never** put the witness
   in a backup or restore path ([ADR-0004](../decisions/0004-durable-storage.md)).

## 2. Start the overlay

A minimal `kustomization.yaml` in your private repository, pinned to a release:

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - https://github.com/runlevel-six/familiar//deploy/base/workers?ref=v1.0.0
  - https://github.com/runlevel-six/familiar//deploy/base/model-gate?ref=v1.0.0
  - https://github.com/runlevel-six/familiar//deploy/base/control-plane?ref=v1.0.0
  - pv.yaml            # your two local PersistentVolumes
  - secrets.yaml       # your sealed Secrets
configMapGenerator:
  - name: familiar-policy
    namespace: familiar-v3
    files: [policy.json]
    options: {disableNameSuffixHash: true}   # policy edits activate in place
images:
  - name: ghcr.io/runlevel-six/familiar-control
    digest: sha256:<digest of the release's familiar-control image>
  - name: ghcr.io/runlevel-six/model-gate
    digest: sha256:<digest>
```

Images are public on `ghcr.io/runlevel-six/*` for linux/amd64 and linux/arm64. Pin digests, never tags.

Then add patches for your site values. Each base's README and manifest headers list what they expect, and
[deploy/base/README.md](../../deploy/base/README.md#what-a-site-overlay-supplies) lists everything an overlay
supplies. For the control plane:

- `-owner`: the identity your single sign-on proxy puts in `Remote-User` for you;
- `-origin`: the front door's origin, such as `https://familiar.example.org`;
- the Ingress host and your proxy's middleware (the base names a Traefik middleware; replace it with yours);
- `-node`: the node whose capacity admission checks, and `-prom-url` for your Prometheus.

The [control-plane reference](../reference/control-plane.md#flags) lists every flag.

## 3. Make the Secrets

Generate every key on the machine that seals it, and seal it straight from a pipe so the plaintext never lands on
disk. Each key is at least 32 random bytes.

| Secret (namespace) | Keys | What it is |
|---|---|---|
| `familiar-control-keys` (`familiar-v3`) | `execution`, `csrf` | The execution-token key and the CSRF key. Rotating `execution` invalidates every live token |
| `familiar-brokers` (`familiar-v3`) | `brokers.json` | Each broker's name, the **SHA-256** of its key and its allowed actions: `{"brokers":[{"name":…,"token_sha256":…,"actions":[…]}]}` |
| `<broker>-v3-broker` (the broker's namespace) | `key` | Each broker's own key to the control plane; its hash goes in `brokers.json` |
| `model-gate-v3-anthropic` (`familiar-v3-gate`) | `api-key` | Your Anthropic API key |

The brokers' Secrets come later, with the features that use them (step 7). Each manifest's header names its
Secrets, and [tools/README.md](../../tools/README.md) says what each broker does.

## 4. Write a first policy

`policy.json` is the owner's policy ([ADR-0002](../decisions/0002-application-policy-backend.md)): templates for
each kind of execution, grants, rules, destinations and the admission thresholds under `data.admission`. Start from
the shape of the test fixture [controlplane/internal/policy/testdata/policy.json](../../controlplane/internal/policy/testdata/policy.json)
(synthetic; it defines `tmpl-reasoning`, `tmpl-builder` and `tmpl-investigation`). Grant only what you'll use
first: one project with conversations is enough to start.

The control plane checks the file every `-policy-reload` (10s by default) and validates it before activating it.
An invalid, missing or unreadable policy leaves **no** policy active, so every decision is deny until a valid one
loads. Check each edit before it reaches the cluster.

## 5. Bring up the control plane

Apply the overlay, then check:

1. The `familiar-control` pod in `familiar-v3` is ready. `/readyz` answers 200 with the active policy's version
   only when a valid policy is active and the database answers.
2. The front door loads at your `-origin` after single sign-on, and only for the owner. A request without your
   proxy's header is refused.
3. Back up the database directory as a SQLite database (an online backup or `VACUUM INTO`, not a file copy), and
   never the witness. Start backing it up only once the database exists.

## 6. Add workers and the model gateway

1. The workers base must be in place before the control plane starts workers: it creates the namespace, the network
   policies, the token-less ServiceAccount, the admission policy and the provisioner's Role.
2. The model gateway needs its two Secrets and its broker entry in `brokers.json`.
3. Then add the control plane's `-worker-image` (`familiar-worker`, by digest) and `-model-gate-url`. Until
   `-worker-image` is set, no worker pod starts.

Check: start a conversation in the front door. A worker pod should start in `familiar-v3-workers` under the `kata`
RuntimeClass, reach the gateway, and end when the turn ends.

## 7. Add features one at a time

Each feature is a base, its Secrets, entries in `brokers.json`, control-plane flags and grants in the policy. Add
one, check it, then the next.

| Feature | Base | Needs |
|---|---|---|
| Web research | `research` | SearXNG; `-worker-search-url`, `-worker-fetch-url`; `web-read`'s `SITE_DOMAINS` (your own domains, refused) and a search denylist |
| Knowing the site | `ops` | Read-only identities per broker; `-worker-ops-urls`; the inventory collector |
| Builds | `forge` | GitHub Apps (read, push, pull requests), a fork organization (`FORKS_ORG`); `-builder-image`, `-forge-url`, `-go-proxy-url` and `-go-proxy-open-url`, `-propose-url`; see [enable builds on a repository](enable-builds-on-a-repository.md) |
| Deployments | `forge` (`forge-deploy`) | Argo CD with an API token limited to the listed applications; `-deploy-url`; see [make an app deployable](make-an-app-deployable.md) |
| Audit retention | `log-keeper` | A volume for 400 days of audit lines |

## 8. Keep it running

- **Upgrades:** pin the new release's digests and base refs. The control plane migrates its schema forward when it
  starts, so back up the database first.
- **Sync windows:** if your backups run at a fixed time, keep syncs out of that window (Argo CD sync windows do
  this).
- **Watch it:** the bases ship ServiceMonitors and alert rules, among them alerts for a model gateway that is down
  or can't settle spend with the control plane, and for a stale audit trail.

## When something is refused

familiar fails closed, so a missing piece usually shows up as a refusal, not an error:

- **Every decision is deny:** no valid policy is active (`/readyz` says so).
- **A worker or build never starts:** no image flag set, admission is deferring heavy work (check Prometheus is
  reachable and fresh), or the workers' admission policy refused the pod (the namespace's events say why).
- **A broker call fails:** its key's hash isn't in `brokers.json`, the action isn't in its list, or the policy has
  no grant for it. The audit line names the reason.
