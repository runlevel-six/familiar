# Try familiar on your laptop

*Tutorial: about 10 minutes. You will run the real control plane with a made-up site, then use the front door the
way an owner does: read a conversation, decide what GIDEON is waiting on, review a build, approve a deployment and
look around the site map.*

Nothing here reaches a cluster or a model provider. The demo replaces both with fakes and fills the front door with
invented work.

## What you need

- Go (the version in `controlplane/go.mod`)
- A clone of this repository
- A browser

## 1. Start the demo

From the repository root:

```sh
cd e2e
FAMILIAR_DEMO=1 FAMILIAR_DEMO_HOLD=30m go test -run TestDemo -timeout 40m -v .
```

The first run builds the binaries, which takes a minute. When it's ready it prints:

```
DEMO: open http://127.0.0.1:8899/app/ (signed in as "owner"; made-up data)
```

Leave it running; it stops by itself after 30 minutes, or when you press Ctrl-C. Either way it stops every process
it started.

If it fails with `address already in use`, something on your machine holds a port the demo needs: 9100 (the
brokers' metrics; a local node-exporter often holds it) or 8899 (the front door; choose another with
`FAMILIAR_DEMO_ADDR=127.0.0.1:<port>`).

## 2. Find your way around

Open the address it printed. You land on **Home**, which starts with what **Needs you**: one card for each decision
GIDEON is waiting on. Below them come conversations where it's **Your turn**. On a real site, Home also lists the
work that's running (**Working**), work held up on something outside your control (**Waiting**), and a folded
**Completed** list. The line at the top is what's left of the month's budget for models (made up, here $40).
- **Left:** navigation, and the project picker. The picker narrows every list to one project; try
  **weather-station**, then switch back to **All projects**. The button at the top of the column folds it away
  (or press `[`).
- **Right:** the site's context: its health (the reading admission uses before starting heavy work), what needs
  you, and what runs next. The button at the top right of the page hides this column on every page.
- **Turn on notifications** (bottom left) asks the browser to tell you when something needs you or your work
  finishes. The demo has no key to send them with, so there it says notifications aren't set up.

Make the window narrow, like a phone: navigation moves to a bar along the bottom.

## 3. Read a conversation

On Home, under **Your turn**, open **"How should I back up the weather station's database?"**. This is a design
conversation with GIDEON. Notice:
- The header chips show the project (**home-lab**) and the status (**your turn**).
- The **Assignment context** column on the right shows its privacy class (**Private**: site details are allowed
  here), its budget, and the guardrails that hold whatever the model does.
- GIDEON says it asked for public research. It couldn't search the web itself: private work never reaches a public
  destination directly.
- It also asked to see **weather-station**, because the database belongs to that project; the request shows in the
  conversation. A conversation reads only its own project until you say otherwise.

Now open **"The dew point is sometimes above the air temperature…"**. Here GIDEON proposed a build. The context
column shows it under **Proposed work**, with its success criteria as a checklist. The composer's amber button now
reads **Review proposed build**.

## 4. Follow a conversation's work

Open **"Can the station page show the last 24 hours as a chart?"**. You already approved the build GIDEON proposed
here, so the conversation shows it starting and its pull request opening. Then you asked whether anything should
change before you merge, and GIDEON suggested a follow-up.

In the context column, **This conversation's work** lists each change and where it is (**pull request open**), and
links to **1 next step waiting for you**. A conversation keeps its builds together like this from the first
proposal to the release, so you can come back to it later and see what's done.

## 5. Decide what's waiting for you

Go back to **Home**. Everything under **Needs you** is a card you decide on, and the explanation above each kind
says what approving does:
- **New models**: a newer version of a model is ready. Nothing uses it until you choose.
- **Deployments to approve**: the exact change, what deploying it touches on the site, and what happens if the app
  doesn't stay healthy.
- **Builds to approve**: you can edit the objective, criteria and checks first. On a real site the card also says what
  finished builds like it have cost.
- **Requests to see another project**: the card lists exactly what approving would let that one conversation read,
  and what it still couldn't.
- **Next steps GIDEON proposes**: here, the follow-up change to the chart's pull request. **Start the changes** runs a
  follow-up build on the same branch, and you can edit the text first.
- **Skills to review**: approval covers exactly this text (its digest), and a skill can only narrow what a task may
  do, never widen it.
- **Research to release**: read the brief as if you were typing it into a public search engine yourself.
- **Notes to confirm.**

Try **Confirm** on the note, then look at it under **Knowledge**.

## 6. Review a build

Open **Builds**, then **"Move the unit conversions into one internal/units package"**. Its panel has four tabs:
- **Overview:** what the code and security review found, what changed, the checks that ran, and the independent
  verdict.
- **Changes:** each file's diff, with line numbers.
- **Checks:** your commands, and the verifier's output.
- **Pull request:** where to review and merge it, and its status as Familiar last saw it.

The context column's **Work time** counts only while the build runs. If Familiar itself has a problem, a build
waits and carries on afterwards instead of failing.

## 7. Approve a deployment

Open **Deployments**, then the waiting change to **weather-station**, and open its build.
1. The **Deployment** tab shows the steps, the health watch and the rollback plan.
2. On Home, the same deployment's card also says **What deploying this touches**: what runs in the `weather`
   namespace, who else may reach it (so may depend on it), and what it may reach.
3. Click **Approve and deploy**. In the demo, a stand-in forge and Argo CD answer.
4. Within seconds the stepper moves through merged and synced to **Healthy**, and the health bar fills over five
   minutes.

## 8. Look around the site

Open **Site**. Familiar draws the site from its inventory, the same records GIDEON reads:
- The **Site map** has one box per namespace, with its workloads and the memory they request. An arrow means a
  network policy lets one namespace reach another: what's allowed, not traffic seen.
- Click **weather** for that namespace's map: its Argo CD app, the ingress, service, workloads and storage, and what
  it may reach outside. The panel above it names the Familiar project behind it and its recent builds.
- Click **station** (the workload). Its page lists every connection: what deploys it, who may reach it, what it
  mounts, and the image it runs.
- The search box finds anything by name: try `vault`.

The tiles below the map count what was collected. The five namespaces aren't classified yet: they have no
criticality or management setting, which you'd confirm one by one when GIDEON proposes them.

## What you've seen

- The owner talks to one agent, through one front door.
- GIDEON can propose anything, but research, notes, builds, next steps, skills, access to other projects and
  deployments all wait for an explicit decision.
- What you approve is exact: the brief's text, the skill's digest, and for deployments the commits and the diff.
- The site map and what a deployment touches come from the site's records, not from GIDEON's description.

Next: [the architecture](../explanation/architecture.md) shows what enforces this, outside the model.
