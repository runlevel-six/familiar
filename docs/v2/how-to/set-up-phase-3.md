# Set up Phase 3: the reader and its digest

How to bring up the quarantined reader ([feed-reader](../reference/feed-reader.md))
and the owner's digest bot ([ARGUS](../reference/argus.md)) on a cluster that
already runs Phases 1 and 2. You need: a feed archiver with a Fever API and
separate accounts, the Matrix homeserver from Phase 1, and admin access.

Secrets go straight from where they're made into a Secret. Never paste one
into a command line or a file that stays around.

## 1. The reader's feed account

On the archiver, create a **non-admin** account used only by the reader, and
subscribe it to security-advisory feeds only (your distribution's notices, the
projects you run, Kubernetes' CVE feed). Check from that account that it sees
none of your own feeds: the reader's key must not reach your reading (D39).

The Fever key is `md5("<user>:<password>")` in hex. Make it into the Secret
without echoing the password, for example from a password manager:

```sh
read-password-somehow | python3 -I -c 'import sys,hashlib; sys.stdout.write(hashlib.md5(("<user>:"+sys.stdin.read().strip()).encode()).hexdigest())' \
  | kubectl -n familiar-agents create secret generic feed-reader-fever --from-file=fever-key=/dev/stdin
```

If the archiver refuses private addresses (it should), the reader still
reaches it: the reader calls the archiver, not the other way round.

## 2. The model-gate key

Create an Anthropic API key for the reader alone, with a low spend limit, and
add it to model-gate's Secret as `reader`, next to `watch-officer`. With the
key on the clipboard (macOS):

```sh
pbpaste | python3 -I -c 'import json,sys; print(json.dumps({"stringData":{"reader":sys.stdin.read().strip()}}))' \
  | kubectl -n familiar-system patch secret model-gate-keys --type merge --patch-file /dev/stdin && pbcopy < /dev/null
```

## 3. ARGUS's Matrix account and room

Create the account in MAS (no password, not admin) and issue a compatibility
token for a fixed device, captured into a private file:

```sh
kubectl -n matrix exec deploy/ess-matrix-authentication-service -c matrix-authentication-service -- \
  mas-cli manage register-user --yes --no-admin --display-name ARGUS argus
umask 077
kubectl -n matrix exec deploy/ess-matrix-authentication-service -c matrix-authentication-service -- \
  mas-cli manage issue-compatibility-token argus ARGUS_BOT > /tmp/argus-issue.out 2>&1
sed -n 's/.*Compatibility token issued: \(mct_[A-Za-z0-9_]*\).*/\1/p' /tmp/argus-issue.out | tr -d '\n' \
  | kubectl -n familiar-system create secret generic argus-matrix --from-file=access-token=/dev/stdin
shred -u /tmp/argus-issue.out
```

Check the Secret isn't empty (length only):
`kubectl -n familiar-system get secret argus-matrix -o jsonpath='{.data.access-token}' | base64 -d | wc -c`.
An empty one means the token line wasn't matched. Run
`mas-cli manage kill-sessions argus` before issuing another.

Create the room **as ARGUS**, with only you invited. Through a port-forward to
the homeserver's client API, `POST /_matrix/client/v3/createRoom` with ARGUS's
token and:

```json
{"preset": "private_chat", "visibility": "private", "name": "ARGUS · advisories",
 "invite": ["@you:example.org"],
 "initial_state": [{"type": "m.room.encryption", "state_key": "", "content": {"algorithm": "m.megolm.v1.aes-sha2"}},
                   {"type": "m.room.history_visibility", "state_key": "", "content": {"history_visibility": "invited"}}],
 "power_level_content_override": {"users": {"@you:example.org": 100}, "invite": 100, "kick": 100, "ban": 100}}
```

Room version 12 gives the creator top power implicitly and refuses
`power_level_content_override.users` naming the creator. Keep the returned
room ID and accept the invite in your client. GIDEON is never invited.

## 4. Site values

In your overlay (see [`deploy/overlays/example`](../../../deploy/v2/overlays/example/kustomization.yaml)):

- `FEVER_URL` on the `feed-reader` CronJob.
- Two additions to the `feed-reader-egress` policy: the archiver's Service
  name in its DNS rule, and the archiver's pods on their **container** port.
- `MATRIX_USER_ID` and `MATRIX_ROOM_ID` on the `argus` Deployment.

## 5. Apply

The tool servers roll with a new image, so stop Hermes first (see
[Build and publish the images](build-and-publish-images.md)):

```sh
kubectl -n familiar-agents scale deploy/hermes --replicas=0
kubectl -n familiar-agents wait --for=delete pod -l app.kubernetes.io/name=hermes --timeout=180s
kubectl apply -k <overlay>
```

Check that `feed-reader-egress`, `argus` and `model-gate-ingress` all report
`Valid=True`. Then run `/reset` in your DM with GIDEON so it picks up the
`advisories` tool and its SOUL guidance.

## 6. Check it works

```sh
kubectl -n familiar-agents create job feed-reader-manual --from=cronjob/feed-reader
kubectl -n familiar-agents wait --for=condition=complete job/feed-reader-manual --timeout=900s
kubectl -n familiar-agents logs job/feed-reader-manual    # one "run complete" line
kubectl -n familiar-system logs deploy/argus              # "posted N items" within INTERVAL
```

- The first run starts at the newest page, and ARGUS's first start begins after
  what's already in the digest, so the first message arrives with the next new
  items.
- Ask GIDEON "any new security advisories that affect us?". It should call
  `advisories` and describe each item as a feed's claim.
- Before trusting it, run the containment drill in the
  [Phase 3 retro](../explanation/phase-3-retro.md#the-containment-drill).
