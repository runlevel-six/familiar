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

## 2. Read a conversation

Open the address it printed. On the left is the list of conversations; pick **"How should I back up the weather
station's database?"**.

This is a design conversation with GIDEON. Notice two things:
- The header shows the project, the privacy class (**private**: site details are allowed here) and the spend so
  far against its limit.
- GIDEON ends with an open question and says it asked for public research. It couldn't search the web itself,
  because private work never reaches a public destination directly.

## 3. Review what's waiting for you

Click the yellow **Waiting for you** box. Everything GIDEON needs from you is here, and nothing in it happens until
you decide:
- **Research to release**: the exact text GIDEON wants to search for. Read it as if you were typing it into a
  public search engine yourself. **Release** sends it; **Reject** is always safe.
- **Notes to confirm**: a decision GIDEON wants every later conversation in the project to remember.
- **Builds to approve**: a code change GIDEON suggests. You can edit the objective, criteria and checks before
  approving.
- **Skills to review**: a reusable procedure. Approval covers exactly this text (its digest), and a skill can only
  narrow what a task may do, never widen it.

Try **Confirm** on the note. It moves to the conversation's side panel under **Project notes**.

## 4. Look at a build

Close the review and click **Builds: code changes**. There is one build, **being checked**: a builder has offered
a commit, and a separate verifier (with no credentials) is about to run the owner's commands on exactly that commit.
In the demo no verifier runs, so it stays there.

Open **Start a build** to see what an owner provides: a repository, what to change, checkable success criteria, and
the commands that prove them.

## What you've seen

- The owner talks to one agent, through one front door.
- GIDEON can propose anything, but research, notes, builds, skills and deployments all wait for an explicit
  decision.
- What you approve is exact: the brief's text, the skill's digest, and for deployments the commits and the diff.

Next: [the architecture](../explanation/architecture.md) shows what enforces this, outside the model.
