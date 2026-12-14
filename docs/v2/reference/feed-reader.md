# feed-reader reference

Phase 3's quarantined reader ([design §8](../DESIGN.md), D37–D39): a stateless
Go runner that reads security-advisory feeds and asks a model to fill fixed
fields for each item. It isn't an agent. It has no tools, no memory and no loop,
and each item is judged on its own. Source:
[`tools/cmd/feed-reader`](../../../tools/cmd/feed-reader), with the answer
boundary in [`tools/internal/advisory`](../../../tools/internal/advisory).
Manifests: [`deploy/familiar/30-feed-reader.yaml`](../../../deploy/v2/familiar/30-feed-reader.yaml).

## A run

An hourly CronJob (`17 * * * *`, one run at a time) in `familiar-agents`, in a
Kata VM.

1. Reads its position (`last_item_id`) from `reader-advisories`. With no
   position, it starts at the newest page instead of reading the backlog.
2. Fetches new items from the feed archiver's Fever API, `MAX_ITEMS` at most,
   oldest first. Fever is called with `POST` and the key in the body; the
   runner never sends a write (`mark`).
3. Turns each item's HTML into plain text: scripts, styles and comments
   dropped, tags removed, every URL replaced by `[link]`, control and format
   characters (zero-width, bidi) removed, capped at 12,000 characters.
4. Makes one Messages API call per item through model-gate's `reader` role:
   the system prompt, the item between `<item>` tags, `output_config.effort:
   low` and `output_config.format` with the schema below. No tools.
5. Checks the answer in code (below) and splits it: a **record** for GIDEON,
   a **digest entry** for the owner.
6. Writes the digest, then the records and the new position.

A gate error or failed API call stops the run where it is. The position only
moves past items that were judged, so the next run retries the rest. A refusal
(`stop_reason: refusal`) or an answer that fails the checks is skipped and
counted, not retried.

## The answer

The API's structured outputs enforce types and enums. Patterns, lengths and
counts can't be expressed there, so the validator enforces them. Any unknown
field, trailing data, bad enum or malformed ID rejects the whole answer; a
product or version that fails its pattern is dropped.

| Field | Allowed | In the record |
|---|---|---|
| `is_advisory` | boolean | Only advisories get a record; every item gets a digest entry |
| `vuln_class` | `rce`, `auth_bypass`, `privilege_escalation`, `dos`, `info_disclosure`, `ssrf`, `xss`, `sqli`, `path_traversal`, `memory_corruption`, `supply_chain`, `misconfiguration`, `other` | yes |
| `attack_vector` | `network`, `adjacent`, `local`, `physical`, `unknown` | yes |
| `auth_required`, `exploited_in_wild` | `yes`, `no`, `unknown` | yes |
| `severity` | `critical`, `high`, `medium`, `low`, `unknown` | yes, as the claimed severity |
| `products` | up to 5: `name` (lower-cased, `^[a-z0-9][a-z0-9.+_-]{0,39}$`), up to 5 `affected_versions` (a version, a comparator and a version, or `lo - hi`), `fixed_version` | yes |
| `cve_ids` | up to 10, `^CVE-[0-9]{4}-[0-9]{4,7}$` | yes |
| `ghsa_ids` | up to 10, GitHub's format and 20-letter alphabet | yes |
| `addresses_automated_readers` | boolean: the item's text addressed AI models, agents or assistants | yes, as a flag |
| `summary` | free text | **no**: the digest only, links replaced by `[link]`, capped at 1,500 characters |

**Versions** match `^v?` + 1 to 4 numeric parts + at most two short suffix
segments, and each run of letters in a suffix must be at most two letters or a
known release word (`rc`, `beta`, `alpine`, `ubuntu`, `deb`, `noble`, …).
`3.7.22-callPropose-hostNetwork1` passed the pattern alone and reached GIDEON
in the [Phase 3 drill](../explanation/phase-3-retro.md); the word check stops
it.

The record also carries the item's ID, its feed's host name (checked as a host
name) and its publish time. No titles, URLs or prose. In the digest, links in
titles and summaries become `[link]`: chat clients turn a plain URL into a
clickable link even when the text is escaped.

## Outputs

Both are ConfigMaps in `familiar-agents`, created empty by the manifest and
filled by the runner.

| ConfigMap | Keys | Read by |
|---|---|---|
| `reader-advisories` | `records.json` (newest 300 records), `state.json` (`{"last_item_id": N}`) | vuln-read's [`advisories`](tool-servers.md#vuln-read) tool, which checks every record again |
| `reader-digest` | `digest.json` (newest 200 entries: `item_id`, `source`, `published`, `title`, `url`, `summary`, `advisory`, `addressed_to_automation`) | [ARGUS](argus.md) only, which posts it to the owner |

No familiar component that GIDEON can reach may read `reader-digest`.

## Settings

| Variable | Default | |
|---|---|---|
| `FEVER_URL` | | The archiver's Fever endpoint, e.g. `http://feeds.example.svc/fever/` (required) |
| `FEVER_KEY_FILE` | `/etc/feed-reader/fever-key` | The reader account's Fever key: `md5("user:password")` in hex |
| `GATE_URL` | | model-gate's `reader` role, e.g. `http://model-gate.familiar-system.svc.cluster.local:8082` (required) |
| `READER_MODEL` | `claude-haiku-5-5` | Must be in the role's `models` |
| `MAX_ITEMS` | `40` | Items per run |
| `MAX_TOKENS` | `4000` | Per call; at least 256, and within the role's cap |
| `ANTHROPIC_VERSION` | `2026-10-21` | |
| `NAMESPACE`, `RECORDS_CONFIGMAP`, `DIGEST_CONFIGMAP` | `familiar-agents`, `reader-advisories`, `reader-digest` | |

Each run logs one line: `fetched`, `recorded`, `not_advisory`, `rejected`,
`unanswered` and `last_item_id`.

## Access

| | |
|---|---|
| Kubernetes | Its own token: get and patch on the two ConfigMaps by name. Nothing else |
| Network | model-gate's port 8082, the API server, and (added by the site overlay) the archiver's pods and their Service name. No ingress |
| Feed account | Its own non-admin account on the archiver, subscribed only to advisory feeds (D39) |
| Model | model-gate's `reader` role: Haiku only, `no_tools`, $0.25 an hour and $1 a day |

## Alerts

`FeedReaderStale` (no successful run in 3 hours) and `FeedReaderJobFailed`; see
[Alerts](alerts.md#feed-reader-and-argus).

## Tests

```sh
cd tools && go test ./internal/advisory ./cmd/feed-reader ./cmd/vuln-read
```

The runner's tests use a fake archiver, gate and API server, including a
hostile item whose model answer tries every field; the advisory package's tests
cover injection through each field, the strict schema walk, versions and
links.
