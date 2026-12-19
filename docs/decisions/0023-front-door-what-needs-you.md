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
- **Completed**, collapsed: finished work, newest first, with what finished since the last visit counted as new (owner, 2026-12-19).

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

## Implementation record

- **§1 Home and §4's header toggle (2026-12-19).**
  - Home groups open work as Needs you, Working, Waiting and Your turn. Needs you holds GIDEON's pending
    requests and proposals, and work stopped for the owner. Under them, collapsed by default, comes Completed
    (owner, 2026-12-19): finished work, newest first, the latest 25, with how many are new since the last visit. Each row has a one-line reason and the action it needs.
  - A completed build whose pull request Familiar watches and nobody has merged sits under Waiting. Pull
    requests from before the watcher, and ones merged through a follow-up build, don't. Empty groups are left out.
    (Fixed the same day: the first deploy listed old pull requests as waiting.)
  - "New conversation" is on Home. The "Waiting for you" page is gone from the navigation: its count is now on
    Home, and includes stopped work. Old `#waiting` links land on Home.
  - "Since you were last here" is kept per device for now. §2's recap will keep it per conversation in the
    control plane.
  - The side column's toggle moved from the More menu to the conversation header. It is remembered per device,
    and shows a dot when the column is hidden and the work has stopped for the owner.
  - The grouping comes from ADR-0022 step 4's `Wait` class.
  - Tests: `TestWaitClass`, four checks in `composer_test.mjs`.
- **§2 recap and §3 change cards (2026-12-19).**
  - Migration 27, a `seen` table. `POST /api/assignments/{id}/seen` is called when the owner opens a
    conversation and when they leave it. Each assignment carries `SeenNS`, so every device starts its recap from
    the same moment.
  - The recap card sits just before the first entry newer than that moment, and fills in as the history
    streams. It lists forge events (checks, merges, releases, deploys), independent checks, runs that stopped
    part-way, and how many times GIDEON replied. Then it says what waits on the owner in the thread: next steps,
    build proposals, stopped builds. It is assembled from the records, with no model call.
  - The side panel shows one card per change: a build with its follow-ups and retries (`retry_of` is now in
    the thread's builds), at the furthest stage any of them reached. That is deployed, released, merged (by any
    of its builds), or its newest build's stage. A finished change folds to one line, and a build whose pull
    request was merged through a follow-up says so. Released and deployed come from the conversation's forge
    events.
  - A turn's tool steps fold into one counted row ("3 steps: read_file, run_command"), opened on click.
  - Tests: `TestSeen`, four checks in `composer_test.mjs`.
- **§4 the left rail and §5 small screens (2026-12-19).**
  - The navigation collapses to a rail of icons, with its count kept, from a button in the brand row or the `[`
    key. It is remembered per device, and each link keeps its name as a tooltip.
  - Below 960 pixels there is a bottom bar: Needs you (with its count), Conversations, Builds, More. More opens
    the full navigation as a sheet. The conversation header's side-column button opens the side column as a sheet
    pulled up from the bottom. Following a link closes either sheet.
  - Approval cards fill the width, with buttons at least 42 pixels high. Pin and copy-link are left off the
    phone's header.
  - Nothing in the front door changes Familiar's own settings or policy today (those are deploy-repo merges),
    so there was nothing to keep off the phone. Raising a limit works there, as decided.
  - Tests: two checks in `composer_test.mjs`.
- **§6 phone notifications (2026-12-19).**
  - `internal/push` sends content-free Web Push notices: an empty POST signed with VAPID (RFC 8292), with no
    payload, so there is nothing to encrypt. Endpoints must be https on Apple's, Google's, Mozilla's or
    Microsoft's push service. The control plane refuses any other, and its network policy allows only those.
  - The signing key is a P-256 key in the sealed `familiar-control-keys` (`push-vapid`; owner's choice), read
    from `-push-key-file`. Without it, notifications are off. `-push-subject` defaults to the front door's origin.
  - Every 30 seconds the control plane lists what should reach the owner: pending next steps, build proposals,
    approvals, deployments and research briefs; the owner's work stopped for them (suspended, awaiting
    approval, waiting on a fault, a stopped build); and the owner's builds that ended in the last day.
  - Each item is announced once (migration 29, `push_sent`). The first run records what is already there without
    announcing it. A new item sends one notice to each device, high urgency when something needs the owner. A
    device the push service has forgotten (404 or 410) is removed.
  - The device's service worker asks `GET /api/push/latest` what to show. The answer holds counts only, such as
    "GIDEON needs you · 2 things wait for you", and tapping opens Home.
  - The front door gains a manifest, icons and the service worker. A per-device button turns notifications on
    or off. On an iPhone, the button asks for GIDEON to be added to the Home Screen first, which is the only
    place iOS allows notices.
  - Tests: `internal/push`, `TestPushItemsOnce`, `TestPushFirstTakeEmpty`, `TestPhoneNotices`, two checks in
    `composer_test.mjs`.
  - Found in the work: step 2's fault rules had been tied to the approval lifetime being set. They hold for
    the owner's work regardless now.
- **Follow-up (owner, 2026-12-19):** the side column could only be hidden from a conversation's header, and
  pages forced it back on. Every page now has the same toggle at the top right, next to the breadcrumbs, and
  pages keep the owner's choice.
- **Follow-up (owner, 2026-12-19):** the installed app has no browser bar, so no way back. In the installed app
  only, a Back arrow sits left of the breadcrumbs. It goes back through the pages visited this session, or Home
  if there are none.
- **Follow-up (owner, 2026-12-19, from a phone screenshot):** More opened a partial sheet, with the page showing
  above it. It now fills the screen above the bottom bar (safe-area aware), with a close button.
