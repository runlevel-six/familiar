# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately, through GitHub's private vulnerability reporting: **Report a
vulnerability** on the repository's Security tab, or
[open an advisory directly](https://github.com/runlevel-six/familiar/security/advisories/new).

Please don't open a public issue or pull request for a vulnerability. Include what you found, how to reproduce it
and what you think it lets an attacker do.

Responses are best effort: this is a personal project with one maintainer. Product-level findings are published
once they are fixed.

## Supported versions

Only the latest 1.0.x release gets security fixes.

## Scope

In scope: the software in this repository that 1.0 deploys:
- the control plane (`controlplane/`), including the front door and its policy engine;
- the brokers (`tools/`) and the model gateway (`model-gate/`);
- the workers and their images (`worker/`);
- the Kubernetes bases (`deploy/base/`): namespaces, network policies, admission policies and RBAC.

The [threat model](docs/threat-model.md) says what each control is meant to stop, and assumes the model is hostile.
A way for a worker, or text a model reads, to get past a control is exactly what we want to hear about.

Out of scope: a site's own overlay and configuration (its policy, secrets, ingress, single sign-on and cluster)
belong to its operator. The code from earlier designs kept for reference (`builder/`, `frontdoor/`, `deploy/v2/`,
`spikes/`, and the v2 binaries in `tools/` that 1.0 doesn't deploy) is not supported.
