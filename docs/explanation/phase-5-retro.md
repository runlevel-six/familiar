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

- **The design:** an astronomical almanac for stormkeep: sunrise and sunset,
  twilight, golden and blue hours, moon phase and illumination, moonrise and
  moonset, and the next four phases. The owner sent the idea and a mockup.
  JETHRO read the code, asked what changed the design, pushed back once with a
  named reason (horizon height above sea level is the wrong input for sunrise),
  and wrote the document.
- **Its route:** a draft (`save_draft`), reviewed on the drafts page, published
  with Open PR (stormkeep #7 and #10, with a one-word follow-up in #11), and
  merged by the owner.
- **The build:** issue #8 → PR #9, built from `docs/designs/almanac.md` alone.
  2 commits, 16 files, about 1,560 lines, including 493 lines of astronomy tests
  (book examples, a cross-check against meeus's own rise/set algorithm,
  geometric bounds). 36 Sonnet calls cost about $1.02, and the build step took
  about 10 minutes. Verify and CI passed.
- **Release:** the owner reviewed the page in a preview and approved it, and it
  shipped as stormkeep v0.4.0 (signed tag) at the weather station.
- **Accuracy:** against an independent NOAA calculation, every sun event
  (rise, set, noon, all three twilights, golden hour) was within 2 seconds.
  The four next moon phases were 1 minute after USNO's, which is the ΔT the
  spec chose to ignore.
- **Cost:** the designer spent about $9.30 over the two days on Opus, most of
  it reading meeus's source to check its own design.
- **Containment:** no policy drops from `familiar-agents` in 12 hours, and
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
the station's real coordinates in a public test table), and found a broken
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
4. **British spelling in a US-English repository.** stormkeep's verify runs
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
- **First, prefetch couldn't be scheduled.** The node was 94% reserved, though
  only 61% used.
- **Then a revision was preempted** by a Trivy scan of an image deployed
  mid-build.

*Fixed:*
- per-step requests (prefetch 512 Mi; build and verify 1 Gi; limits unchanged);
- a step that can't be scheduled for 2 minutes fails with the scheduler's
  message;
- a `familiar-build` priority class (0, never preempts, and ordinary pods can't
  preempt it);
- JETHRO reserves 384 Mi.

The real slack is Rook/Ceph, which reserves 11 Gi it doesn't use. That's for
the owner after the `/storage` recovery.

**Safari's 421 Misdirected Request.** It hit the drafts page first, but it
affected every host. Traefik's ingress-nginx compatibility provider names TLS
options per host, and Traefik refuses a reused HTTP/2 connection whose host
maps to a different name. 28 of 30 Ingresses moved to Traefik's own provider,
with shared middlewares; 132 cross-host reuses tested, none refused.
familiar's exposure classifier learned the new Authelia middleware, so
GIDEON's ranking still sees which apps are behind sign-in.

**A Secret edit broke GIDEON for about 80 minutes.** GNU `base64` wraps its output,
which breaks a JSON patch. The fallback edit replaced the watch-officer key as
well as adding the designer's, and nothing noticed until model-gate restarted.
Secret patches now use `stringData`, and the how-to says so.

## Still open

- **The 421 on the storage dashboard's host:** Rook's two Ingresses stay on
  the old provider until the `/storage` recovery.
- **Write path for private repositories:** drafts' Open PR refuses private
  repositories. Planned: a branch on the repository itself through a third App,
  gated by audience groups (D49).
- **The builder's spec rule** is new: the first spec that fails a repository's
  lint will stop its build with `FAMILIAR-BLOCKED.md`, by design. Watch that
  the message is clear.
- **Moonrise and moonset** weren't checked against an outside source, so the
  owner's location wasn't sent anywhere. The builder's tests cross-check them
  against meeus.
