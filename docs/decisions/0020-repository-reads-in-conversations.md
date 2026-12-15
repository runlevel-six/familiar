# ADR-0020: Repository reads in conversations

- Status: accepted (owner, 2026-12-15). Deployed (familiar-deploy #58, hotfix #59) and verified live.
- Settles / affects: ADR-0010 (classes), ADR-0014 (builds), ADR-0018 (the read-only App); design §9.4a; item X-4
  in the ledger

## Context

A project made for builds (policy site-12, site-13) has build grants only: the builder's sandbox reads the
repository, but a conversation in the same project can't. On 2026-12-14 a conversation about adding SSO to one of
the owner's repositories asked GIDEON to read the code. Its web fetch of github.com was refused ("no grant covers
this action and resource"), which was correct, and GIDEON didn't look for a way around it. The owner wants a
project's conversations to read that project's code.

v2 had `repo-read` (`tools/cmd/repo-read`), a read-only tool server for design sessions: it holds an allowlist of
repositories, refreshes each from GitHub's API as a tarball, and serves `list_files`, `read_file`, `search` and
`git_log`. It isn't a v3 broker: it has its own allowlist and its own tokens, and every caller may read
everything it holds.

## Decision

1. **repo-read becomes a v3 read broker** (`/v3/tools`, `/v3/call`, as the cluster and web brokers), in the forge
   namespace. The worker finds its tools the way it finds the other read brokers' (`FAMILIAR_OPS_URLS`).
2. **The policy is the allowlist.** The broker holds the policy's GitHub repositories, listed by the control plane
   on a broker-authenticated endpoint. It never takes a repository from the caller, and there is no separate list
   to keep in step.
3. **Each call is decided per repository**: action `repo.read`, resource `repo:<id>`. A project's grant names its
   repositories, as its build grant already does, so a conversation reads only its own project's code. Listing
   returns only the repositories the execution may read.
4. **The result carries the repository's class.** A public repository's code is `public`. A private repository's
   code raises the conversation to its class (`internal-private`), as reading the cluster does.
5. **GitHub access is the read-only App** (ADR-0018), the same key the forge roles hold. The owner adds the
   repositories meant for conversations to its installation. Anonymous API access (60 requests an hour) is too
   little, and the v2 personal tokens are retired.
6. **Conversation scopes gain `repo.read` on `repo:*`.** The scope only narrows: the policy's grant still decides.
   `repo.read` is read-only, like `ops.read`. Since 2026-12-15 the control plane sets a conversation's scope from
   its class, whatever the page sends: a front-door tab opened before the deploy had kept starting conversations
   with the old scope, without any sign.

## Alternatives considered

- **Web fetch of github.com for each project.** Lost: public repositories only, and it opens every page on
  github.com rather than one repository.
- **Keep repo-read's own allowlist.** Lost: a second list to keep in step with the policy, and it couldn't tell one
  project's conversation from another's.
- **Read through the forge push broker.** Lost: that broker's credentials can write; a read path belongs in a
  process that holds no write credential.

## Evidence

- Tests: `TestBrokerRepos` (listing filtered by grant and scope, the class raised when a listing names a private
  repository), `TestToolServerTarget` (per-call resource and class), `TestV3PolicyRepos` (policy repositories
  only, per-repository decisions and classes, a public-class repository that is private on GitHub dropped, a
  failed listing retried in 30 s, no tool name a conversation already uses). 64 policy scenarios.
- Live (2026-12-15): a private project's conversation listed only its repository, read it as `internal-private`
  ($0.10). A shareable conversation in a public project listed only its repository, read and searched it (8 reads,
  each allowed as `repo:<id>`, results `public`) and stayed `internal-shareable` ($0.23).
- Found live: repo-read's code search was named `search`, as the web search is. Pydantic AI refuses duplicate
  tool names, so every shareable conversation failed from 01:20 to about 01:35 UTC; fixed by naming it
  `search_code` (#59), with a test. And its first policy listing failed while the control plane restarted with the
  same deploy; a failed listing is now retried in 30 s. The worker also skips a read broker's tool whose name is
  already taken, instead of failing the turn (`BrokerToolNames` tests).

## Trade-offs and security / operational impact

- The read App's key is in a third process. It still can't write anything.
- Code text reaches the model. It is untrusted data, never instructions, as tool output already is.
- The broker keeps a copy of each repository on its volume. Private copies stay in the forge namespace.

## Rollback / migration

Remove `repo.read` from the grants, or the broker's URL from the worker's broker list: conversations can't read
code, and builds are unaffected.
