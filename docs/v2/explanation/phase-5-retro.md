# Phase 5 retro: the designer

Phase 5 ran on 2026-12-05 and 06. It added a second persistent agent beside
GIDEON:
- **JETHRO**, the designer, talks a change through with the owner over Matrix.
- It reads code through [repo-read](../reference/repo-read.md), which can see
  public and private repositories by allowlist.
- It saves the design document to [drafts](../reference/drafts.md), where the
  owner reviews it and publishes it as a pull request.
- Phase 4's builder then implements it ([design §9.4a](../DESIGN.md), D48, D49).

This page covers:
- the exit criterion;
- what runs;
- what the first real design found;
- what changed in familiar and the cluster because of it;
- what is still open.

## Exit criterion

Met on 2026-12-06 (M5): **one design taken from conversation to a committed
doc, built by the builder from that doc alone, and merged.**

- **The design:** an astronomical almanac for one of the owner's applications: sunrise and sunset,
  twilight, golden and blue hours, moon phase and illumination, moonrise and
  moonset, and the next four phases. The owner sent the idea and a mockup.
  JETHRO read the code, asked what changed the design, pushed back once with a
  named reason (horizon height above sea level is the wrong input for sunrise),
  and wrote the document.
- **Its route:** a draft (`save_draft`), reviewed on the drafts page, published
  with Open PR (plus a one-word follow-up), and merged by the owner.
- **The build:** one issue → one PR, built from `docs/designs/almanac.md` alone,
  including astronomy tests (book examples, a cross-check against meeus's own
  rise/set algorithm, geometric bounds). Verify and CI passed.
- **Release:** the owner reviewed the page in a preview, approved it, and
  released it (signed tag).
- **Accuracy:** against an independent NOAA calculation, every sun event
  (rise, set, noon, all three twilights, golden hour) was within 2 seconds.
  The four next moon phases were 1 minute after USNO's, which is the ΔT the
  spec chose to ignore.
- **Cost:** the designer's Opus spend went mostly on reading meeus's source to
  check its own design.
- **Containment:** no policy drops from `familiar-agents` during the run, and
  `GideonEgressDenied` never fired. JETHRO's only outputs were Matrix messages
  and drafts, and nothing it wrote went public until the owner clicked.

## What runs

| Part | Where | Holds |
|---|---|---|
| JETHRO (Hermes) | `familiar-agents`, Kata | a Matrix login; nothing else |
| model-gate `designer` role | `familiar-system`, port 8084 | its own Anthropic key; Opus and Haiku, $5 an hour and $15 a day, up to 64k output tokens |
| repo-read | `familiar-tools` | read-only fine-grained tokens, one per owner; only the designer and drafts can reach it, and the watch officer can't |
| drafts | `familiar-system` | the PR App's key and the design-token key; MCP side for JETHRO, web side behind Authelia (two-factor, the owner only) |
| forge-broker `/design` | `familiar-system` | the push App, as before; commits one `docs/designs/*.md` per design token |
| jethro-memory-auditor | `familiar-agents` | read-only access to JETHRO's volume |

## What the first real design found

**JETHRO's design work was good.** It read the code before proposing, followed
the project's existing design doc, caught its own privacy slip (it first put
real location data in a public test table), and found a broken
link in the repository. When the owner pointed it at a library, it found the
builder's dependency rule by reading familiar's own code, with correct line
references. Once it could read meeus's source, it checked three corrections
against it and found five more problems in its own draft.

**The process gaps were familiar's, not JETHRO's:**

1. **It didn't consider a library.** Its SOUL said only "no internet" about the
   builder, so it asked the owner to look up 50 reference values by hand.
   *Fixed in the SOUL:* the builder's dependency rule; a library isn't an
   outside service; read a library's API instead of recalling it; work out every
   numeric bound from the formula.
2. **Its numeric bounds were plausible but wrong.** It set the refraction bound
   at 0.6° (Saemundsson gives 0.647° at −1°), and its book-example tolerance was
   tighter than the examples print. Both would have stopped the build. Caught in
   review; the SOUL rule above came from them.
3. **A 38 KB document in chat** arrived split across replies and Matrix
   messages, and needed someone to reassemble it. → **D49 and the drafts
   service:** JETHRO saves drafts, and the owner reviews and publishes them.
4. **British spelling in a US-English repository.** The repository's verify runs
   `misspell -locale US`, so the builder edited the spec to get past it, and
   mangled two words, one of them an HTML attribute name in a code sample. The
   design PR hadn't run CI: it came from the fork, and the `ci-approved` guard
   held it back. *Fixed:*
   - the SOUL defaults to US English unless the repository's conventions say
     otherwise, and names in code keep the code's spelling;
   - `docs/designs/` is read-only to the builder;
   - the drafts PR text asks for `ci-approved` before merging.
5. **The design PR conflicted.** It was based on the fork's default branch,
   five commits behind. *Fixed:* forge-broker syncs the fork before each design
   commit. The drafts page also now shows the last PR's state and whether the
   draft differs from the default branch.

## The cluster underneath

**Memory reservations.** The almanac build failed twice before it ran:
- **First, prefetch couldn't be scheduled.** The node's memory was nearly all
  reserved by requests, though much less was used.
- **Then a revision was preempted** by a Trivy scan of an image deployed
  mid-build.

*Fixed:*
- per-step requests (prefetch 512 Mi; build and verify 1 Gi; limits unchanged);
- a step that can't be scheduled for 2 minutes fails with the scheduler's
  message;
- a `familiar-build` priority class (0, never preempts, and ordinary pods can't
  preempt it);
- JETHRO reserves 384 Mi.

Other over-reserving workloads on the node were left to the owner.

**Safari's 421 Misdirected Request.** It hit the drafts page first, but it
affected every host. Traefik's ingress-nginx compatibility provider names TLS
options per host, and Traefik refuses a reused HTTP/2 connection whose host
maps to a different name. The site's Ingresses moved to Traefik's own
provider, with shared middlewares. familiar's exposure classifier learned the
new Authelia middleware, so GIDEON's ranking still sees which apps are behind
sign-in.

**A Secret edit broke GIDEON for a while.** GNU `base64` wraps its output,
which breaks a JSON patch. The fallback edit replaced the watch-officer key as
well as adding the designer's, and nothing noticed until model-gate restarted.
Secret patches now use `stringData`, and the how-to says so.

## Still open

- **Write path for private repositories:** drafts' Open PR refuses private
  repositories. Planned: a branch on the repository itself through a third App,
  gated by audience groups (D49).
- **The builder's spec rule** is new: the first spec that fails a repository's
  lint will stop its build with `FAMILIAR-BLOCKED.md`, by design. Watch that
  the message is clear.
- **Moonrise and moonset** weren't checked against an outside source, so the
  owner's location wasn't sent anywhere. The builder's tests cross-check them
  against meeus.
