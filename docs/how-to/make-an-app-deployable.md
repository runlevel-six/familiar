# Make an app deployable

*How-to: let Familiar merge and deploy verified changes to one Argo CD application, with your approval of each exact
change, health watching and automatic rollback.*

Start with an application nothing depends on. familiar's own canary was built for this.

You need:
- builds already enabled on the app's deploy repository ([how-to](enable-builds-on-a-repository.md)), which must be
  on Gitea;
- the forge broker's deploy role running.

## 1. Make the Argo application manual

Argo CD only allows a rollback when auto-sync is off. In the ApplicationSet element for the app, set `auto: "no"`.
Familiar syncs it after you approve each change, and never prunes.

## 2. Give the deploy role one application

In the Argo project, add a role that can only get and sync this application (in Argo, sync also covers rollback):

```yaml
roles:
  - name: familiar-deploy
    policies:
      - p, proj:<project>:familiar-deploy, applications, get, <project>/<app>, allow
      - p, proj:<project>:familiar-deploy, applications, sync, <project>/<app>, allow
```

Mint its token and seal it straight into the deploy role's secret, without ever displaying it:

```sh
set -o pipefail
argocd proj role create-token <project> familiar-deploy --core -t | tr -d '\n' \
  | kubectl create secret generic argo-deploy-token -n familiar-v3-forge --from-file=token=/dev/stdin --dry-run=client -o yaml \
  | kubeseal --cert <your sealed-secrets cert> --format yaml > secrets/argo-deploy-token.yaml
```

List the application in the deploy role's `DEPLOY_APPS`. The broker refuses any other.

## 3. Let the bot merge, on that repository only

In Gitea, add the builder bot to the merge allowlist of the deploy repository's main branch. Set required approvals
to 0 for that repository: your approval happens in Familiar, of the exact fingerprint, and Familiar merges only at
exactly the approved commit.

## 4. Mark the repository deployable in the policy

```json
{"id": "<app>-deploy", "project": "apps", "upstream": "gitea:<org>/<app>-deploy", "default_branch": "main",
 "context_class": "internal-private", "toolchain": "kustomize",
 "deploy_app": "<app>", "observe_minutes": 5, "deploy_authority": "A2"}
```

- `observe_minutes`: how long the app must stay healthy before success (0–120, default 5).
- `deploy_authority`: `A2` (each deployment approved) is the default. `A3` (deployments start approved, with every
  other safeguard) is a standing grant: give it only on evidence. **Promotion evidence** (`GET
  /api/promotion-evidence`) shows each repository's record from Familiar's own data.

## 5. Try a change you can see fail

Before trusting it, prove the failure path:
1. Start a build that breaks the app's health check (the canary has `HEALTHY=false` for this).
2. Approve the deployment.
3. Watch it merge, sync, go Degraded, and roll back.
4. Check that the repository is suspended and a revert build has opened.
5. Resume the repository in **Builds**, and approve the revert's deployment.

See the [M4.5 verification](../records/m4.5-verification.md) for what this looked like on the canary, and
[ADR-0016](../decisions/0016-deployment-effects.md) for the design.
