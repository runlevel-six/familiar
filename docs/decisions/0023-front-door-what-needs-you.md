# ADR-0023: A front door built around what needs you

- Status: accepted (owner, 2026-12-19; decisions in §7)
- Settles / affects: ADR-0007 (owner UI), ADR-0021 (change threads), ADR-0022 (park, don't fail)

## Context

After the first blind test of change threads (2026-12-17 to 19), the owner reported three things about the front
door:

- **Busy screens.** The left navigation and the right context column crowd the conversation and the build page.
  The collapsible lower part of a build's centre area is liked, because it gives the conversation room.
- **Coming back.** After time away it takes reading to find where things stand: which build is where, what
  waits on the owner, what happened meanwhile.
- **Small screens.** The installed app is usable on a phone, but not designed for it. Below 960 pixels the
  navigation and context column are hidden, and nothing replaces them.

Some of it exists, unevenly: a "Waiting for you" page with a count; "Show or hide the context column" in the
conversation's More menu, remembered per device but easy to miss; status chips per build.

The same survey as ADR-0022 (general assistants, coding agents, operations agents, 2026-12-18 and 19) found the
same answers across vendors:

- **A home grouped by what needs you.** Claude Projects' Overview groups threads as Waiting on you, Ready for
  review, Working, Landing, Resolved. ChatGPT dots list tasks by last update, each marked when it needs input.
- **A recap on return.** Rootly's "catch me up" (problem, status, working theory, open questions, next step);
  incident.io keeps one summary edited in place, with the detail threaded under it.
- **Panels on demand.** Gemini's progress chip opens the work panel; Claude's Overview pane closes, and its
  button shows a dot when something inside waits on you; Devin remembers per session whether a pane was open and
  folds repeated activity into one counted row.
- **One card for a pull request's life.** Claude's Changes card and Grok Build's cards carry diff size, CI state,
  "fixing the build", merged. None goes past the merge; Familiar's threads go on to release, deploy and health.
- **The phone approves and watches.** Claude, Codex, Cowork and Manus treat mobile as an inbox of decisions plus
  status, with push only for "finished" and "needs you". Claude Code doesn't offer its loosest permission mode
  on mobile at all.

## Decision

### 1. Home is "where things stand"

Home groups everything open (conversations, builds, releases, deployments) by what it needs:

- **Needs you:** approvals, questions, limits reached, failures to decide on (ADR-0022's "needs you").
- **Working:** holding compute now.
- **Waiting:** on CI, a merge, a release, a deployment; parked for Familiar's own fault, with the reason.
- **Done since you were last here**, then collapsed.

Each item is one line: its title, its stage, why it's there, and the one action it needs. "Waiting for you"
becomes Home's first group, not its own page. Home also starts things: a new conversation can be started from
it, on the desktop and the phone.

### 2. "Since you were last here"

Opening a conversation after time away shows a recap above the newest messages: what changed in its thread
(builds, checks, merges, releases, deployments), what waits on the owner, and GIDEON's last resume note (ADR-0022
§4). It is assembled from the thread's records, not written by the model, so it costs nothing and can't drift.
"Last here" is kept by the control plane per conversation, so the phone and the desktop agree.

### 3. One card per change in the thread

The thread panel shows each change as one card that moves through its life: build, pull request (`+N −M`,
checks), merged, released, deploying, healthy. A finished change folds to one line. Inside a conversation,
GIDEON's tool calls and the watcher's evidence fold into one counted row per turn ("read 4 files, checked CI"),
opened on click.

### 4. Panels open on demand

- **Left navigation** collapses to a rail of icons, with its count badges kept; one click or a key expands it.
- **The context column** gets a visible toggle in the page header, not the More menu. Closed, the toggle shows a
  dot when something in it needs the owner.
- Both are remembered per device, as the context column is today. The build page's collapsible lower area stays.

### 5. Small screens

Below 960 pixels:

- **A bottom bar:** Needs you (with its count), Conversations, Builds, More.
- **The context column becomes a sheet** pulled up from the bottom.
- **Approval cards fill the width** and state the operation, the target, the consequence and how to undo it, with
  Approve and Decline buttons. Approval is per action ("approve once"); nothing carries over to similar actions.
- **What the phone doesn't do:** anything that changes Familiar's own settings, policy or a cap beyond a single
  item's limit. Those stay on the desktop. Approving, replying, raising one item's limit and ending work all
  work on the phone.

### 6. Notifications

The installed app notifies for two things only: **needs you**, and **finished or stopped**. Tapping one opens the
item. The notification itself says only "GIDEON needs you" or "A build finished", with no content from the
conversation, because it passes through the phone maker's push service. The detail is fetched after sign-in.

Web Push needs keys (a new secret, sealed by the owner) and an outbound route from the control plane to the
browser vendors' push services. That route is an owner decision (§7).

### 7. Open decisions for the owner

1. **The push channel:** standard Web Push through the browser vendors' services (recommended: content-free
   notices, nothing new to run), a self-hosted relay such as ntfy (one more service, and the phone still needs
   its maker's push service to wake), or no push for now? Decided (owner, 2026-12-19): **Web Push.**
2. **Home replaces "Waiting for you"** (recommended), or both stay? Decided (owner, 2026-12-19): **Home replaces
   it**, and a new conversation can be started from Home (§1).
3. **The phone's limits** (§5): is raising one item's limit from the phone acceptable, or desktop only? Decided
   (owner, 2026-12-19): **raising a limit from the phone is fine.**

## Alternatives considered

- **A separate mobile app.** It lost: the installed web app already signs in through the same front door; a
  native app adds a build chain and a store review for no capability the owner asked for.
- **A model-written recap** on return. Better prose, but it costs every time, can be wrong, and needs the model to
  be running. The records already hold the facts; GIDEON's own words come in through its resume note.
- **Chat-only, no Home board.** Simpler, but every question about where things stand then needs a turn and its
  spend, and several threads at once can't be seen together.

## Trade-offs and security / operational impact

- **No new power over the site.** Everything here presents records and existing actions. Approvals keep their
  exact-effect checks (ADR-0016) and their audit.
- **Push (if chosen):** a new secret and a new egress, carrying content-free notices. A stolen key could send
  false "needs you" notices, never approve anything.
- **Privacy:** recaps and cards show what the conversation already shows, to the signed-in owner.
- **Operator burden:** less. One place says what needs the owner, on any screen.

## Rollback / migration

Each part is front-door code behind the existing API, plus one field ("last here" per conversation) and, if
chosen, a push subscription table. Reverting the front door restores today's pages; the data stays harmless.

## Order of work

1. Home grouped by what needs you (§1), and the context toggle in the header (§4): the quickest relief.
2. The recap (§2) and the change cards (§3), once ADR-0022's reasons and resume notes exist.
3. The left rail and folded activity (§4).
4. Small screens (§5).
5. Notifications (§6), once the channel is decided.
