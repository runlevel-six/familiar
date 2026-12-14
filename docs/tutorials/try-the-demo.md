# Try familiar on your laptop

*Tutorial: about 10 minutes. You will run the real control plane with a made-up site, then use the front door the
way an owner does: read a conversation, review what GIDEON is waiting on, and look at a build.*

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

Open the address it printed. You land on **Home**: what waits for your decision, what's active, and what finished
recently.
- **Left:** navigation, and the project picker. The picker narrows every list to one project; try
  **weather-station**, then switch back to **All projects**.
- **Right:** the site's context: its health (the reading admission uses before starting heavy work), what waits for
  you, and what runs next.

## 3. Read a conversation

Under **Active work**, open **"How should I back up the weather station's database?"**. This is a design
conversation with GIDEON. Notice:
- The header chips show the project and the status (**your turn**).
- The **Assignment context** column on the right shows its privacy class (**Private**: site details are allowed
  here), its budget, and the guardrails that hold whatever the model does.
- GIDEON says it asked for public research. It couldn't search the web itself: private work never reaches a public
  destination directly.

Now open **"The dew point is sometimes above the air temperature…"**. Here GIDEON proposed a build. The context
column shows it under **Proposed work**, with its success criteria as a checklist. The composer's amber button now
reads **Review proposed build**.

## 4. Review what's waiting for you

Click **Waiting for you** in the navigation. Everything GIDEON needs from you is here:
- **Deployments to approve**: the exact change, and what happens if the app doesn't stay healthy.
- **Builds to approve**: you can edit the objective, criteria and checks first.
- **Skills to review**: approval covers exactly this text (its digest), and a skill can only narrow what a task may
  do, never widen it.
- **Research to release**: read the brief as if you were typing it into a public search engine yourself.
- **Notes to confirm.**

Try **Confirm** on the note, then look at it under **Knowledge**.

## 5. Review a build

Open **Builds**, then **"Move the unit conversions into one internal/units package"**. Its panel has four tabs:
- **Overview:** what changed, the checks that ran, and the independent verdict.
- **Changes:** each file's diff, with line numbers.
- **Checks:** your commands, and the verifier's output.
- **Pull request:** where to review and merge it.

## 6. Approve a deployment

Open **Deployments**, then the waiting change to **weather-station**, and open its build.
1. The **Deployment** tab shows the steps, the health watch and the rollback plan.
2. Click **Approve and deploy**. In the demo, a stand-in forge and Argo CD answer.
3. Within seconds the stepper moves through merged and synced to **Healthy**, and the health bar fills over five
   minutes.

## What you've seen

- The owner talks to one agent, through one front door.
- GIDEON can propose anything, but research, notes, builds, skills and deployments all wait for an explicit
  decision.
- What you approve is exact: the brief's text, the skill's digest, and for deployments the commits and the diff.

Next: [the architecture](../explanation/architecture.md) shows what enforces this, outside the model.
