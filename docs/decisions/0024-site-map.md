# ADR-0024: The site map: what depends on what

- Status: accepted (owner, 2026-12-19; decisions in §5)
- Settles / affects: ADR-0012 (site operations data: the inventory), ADR-0016 and ADR-0021 (deploys), ADR-0023
  (the front door)

## Context

Familiar already keeps an inventory of the site (ADR-0012). A collection every 6 hours reads the cluster
(never Secrets or ConfigMaps).

- **Entities:** namespaces, workloads, services, ingresses, persistent volume claims, storage classes, images,
  Argo CD applications and their source repositories.
- **Relations:**

  | Relation | From | To |
  |---|---|---|
  | `in` | something | its namespace |
  | `runs` | a workload | an image |
  | `mounts` | a workload | a volume claim |
  | `selects` | a service | a workload |
  | `routes` | an ingress | a service |
  | `deploys` | an Argo CD app | a namespace or workload |
  | `source` | an Argo CD app | its repository |
  | `uses` | a volume claim | a storage class |

- **Status:** each relation is `observed` (read from the object) or `inferred` (worked out, such as a
  service's label selector matching a workload).
- **Classes:** the owner classifies namespaces and entities (endorsements) as private, shareable or public, and
  the policy uses that to decide what context can go where.

GIDEON can look entities and relations up (`inventory`, `inventory_relations`). The owner sees only four
counts at the top of the Site page. On 2026-12-19 the owner asked what they were for, and said that GIDEON
doubling as a CMDB for the site would be worth having. They suggested a graphical view of the relations,
within a namespace and across namespaces.

Two gaps stand out.

- **What depends on what across namespaces isn't recorded.** An app that uses a database in another
  namespace, or a backup that writes to another's storage, has no edge today. The best source that
  doesn't need Secrets or ConfigMaps is the network policy: where a namespace has one, it states which
  namespaces may reach which, and on which ports.
- **The inventory doesn't link to Familiar's own world.** The policy names each project's repositories, its
  deploy repository and its Argo CD application (`deploy_repo`, `watch_app`). The inventory has the same
  application and the namespace it deploys. Joining them answers "what does this conversation's project
  run, and where". It also answers "which project owns this namespace", and "what did Familiar last change
  here" (builds, deploy pull requests, watched rollouts).

## Decision

The inventory becomes a **site map**: the owner can browse it, and GIDEON uses it to say what a change touches.
Nothing here writes to the cluster.

### 1. Purpose

- **For the owner:** "what is this, what does it depend on, what depends on it, and who changed it last".
- **For GIDEON:** a proposal names what it touches. A deploy card can say "this changes the app's
  application: one workload, its volume claim and its backup job; nothing outside the namespace depends on it."

### 2. New relations

1. **`reaches`:** a namespace or workload that a network policy allows to reach another one, with the port.
   Read from NetworkPolicy and CiliumNetworkPolicy objects. Allows to outside names (`toFQDNs`) become
   `reaches` edges to an `external` entity named by the host. These are the cross-namespace edges.
2. **`owned_by`:** an Argo CD application linked to the Familiar project whose policy entry names it. Its
   `source` repository is linked to the project's deploy repository, and the project's app repository joins
   in the same way. This is assembled in the control plane from the policy and the inventory, not read from
   the cluster.
3. **Familiar's own work:** a build, deploy pull request or watched rollout is linked to the application and
   namespace it changed. This comes from records Familiar already keeps (deploy watches, deployments).

Hostnames, IP addresses and ports are site details. They stay in the private record and in the owner's view.
Like every inventory read, they never reach a public conversation without the owner (ADR-0010).

### 3. What the owner sees

- **An entity page** for any entity, reached from search, a link, or a node in the map. It shows the entity's
  attributes, its class, and its neighbours grouped by relation (observed and inferred shown apart, with the
  evidence). It also shows its resource history where there is one, and Familiar's work that touched it,
  newest first.
- **The site map:** an overview with one node per namespace, sized by memory requested. Edges are `reaches`
  between namespaces, grouped by Argo CD project. Clicking a namespace opens its own map.
- **A namespace map:** its Argo CD application, then workloads, services and ingresses, then volume claims
  and storage, laid out in layers left to right, with outside edges at the edge of the view. Filters for
  relation kinds; inferred edges are dashed.
- **Search** across entities by name, from the Site page.
- **The Site page's counts** become a summary line plus the overview map (the counts stopped being styled as
  links on 2026-12-19).

The front door has no build step and no dependencies. The maps are SVG drawn by a layered layout written for
this, not a general graph library. The views are small (a namespace has tens of nodes, the overview one node per
namespace), and a layered layout reads better than a force layout for "deploys, then runs, then stores".
Revisit if that proves too limiting.

### 4. What GIDEON gets

- `inventory_neighbors(entity, depth)`: everything within one or two relations, with each relation's status.
- **Blast radius on deploy and settings cards:** the control plane works out what a deploy pull request's
  application touches and puts it on the card. Like the rest of the card, it is computed from records, not
  from the model's description.

### 5. Open decisions for the owner

1. **Reading network policies:** the collection gains read access to NetworkPolicy and CiliumNetworkPolicy
   objects (cluster-wide list and get). That is a new read privilege. They hold no secrets, but they do hold the
   site's network layout. Decided (owner, 2026-12-19): **yes.**
2. **The first view:** the namespace map first (smaller, and the one a conversation links to), or the
   overview? Decided (owner, 2026-12-19): **the overview first, then drill down** into a namespace.
3. **Blast radius on cards** from the start, or after the views have been used for a while? Decided (owner,
   2026-12-19): **from the start.**

## Alternatives considered

- **An off-the-shelf CMDB or graph tool** (NetBox, a graph database, a Kubernetes visualiser). Each is another
  service to run and secure. Each needs its own copy of the site's data, outside the policy that classifies
  that data. And none of them knows Familiar's projects and work, which is the join that makes this useful.
- **A force-directed graph library in the front door.** It is general, but it's a new dependency in the page
  the owner approves from, and it draws a namespace's layers as a hairball.
- **Reading Secrets or ConfigMaps for connection strings.** It would find more edges, but reading them is what
  the inventory was designed never to do.

## Trade-offs and security / operational impact

- **New privilege (decision 1):** read-only list and get on network policies.
- **No new writes, credentials or dependencies.**
- **Data class:** the map is the inventory's class. Hostnames and ports stay private.
- **Cost:** collection reads a few dozen more objects. Layout runs in the browser.
- **Operator burden:** none new; classifying namespaces stays as it is.

## Rollback / migration

New relation kinds are new rows. Dropping them leaves today's inventory. The views are front-door code over the
existing read APIs plus a neighbours endpoint. No migration is needed for the views; the `owned_by` join is
computed, not stored.

## Order of work

Reordered after the owner's decisions (the overview first needs the cross-namespace edges):

1. **`reaches` from network policies**, and the collection's read access to them.
2. **The entity page and search**, over the relations that exist. Every map node leads to an entity page.
3. **The overview map**, with drill-down into **the namespace map**.
4. **The `owned_by` join and Familiar's work on the entity page.** This links conversations, builds and deploys
   to what they changed.
5. **`inventory_neighbors`** for GIDEON, and **blast radius** on deploy and settings cards.

## Implementation record

- **Step 1, `reaches` from network policies (2026-12-19).**
  - The collector lists NetworkPolicy and CiliumNetworkPolicy objects. Its ClusterRole gains list on those two
    kinds, and both join `inventory.Kinds`, so a complete collection includes them.
  - The normalizer (`internal/inventory/netpol.go`) reads what each policy allows. From the workloads a policy
    applies to (or their namespace), it links to the peer's workloads (or namespace) and to outside names,
    entities and CIDRs, which become `external` entities. Ingress rules link from the peer.
  - Ports go in the relation's evidence. DNS to kube-dns is left out.
  - A peer the selectors can't place is listed as unknown, not guessed: match expressions, or namespace labels
    nothing has.
  - Tried on live data before shipping (read-only, locally; results in the private ledger): it produced
    cross-namespace, within-namespace and outside `reaches` relations, and listed a few rules as unknown (match
    expressions, a namespace selector matching nothing), as designed.
  - Test: `TestReachesFromPolicies`.
- **Step 2, the entity page and search (2026-12-19).**
  - `GET /api/inventory/entity?id=` returns one entity, its relations both ways, each neighbour's kind and name,
    and the accepted endorsements for it and its namespace.
  - The front door shows it at `#e=<id>`. The page has what it is (its attributes, labels left out), its class if
    the owner endorsed one, and its connections grouped by how they read from its side ("May reach", "May be
    reached from", "Deployed by", "Gets traffic from service"…). Each neighbour links to its own page, and
    inferred or stale connections are marked, with ports from network policies shown.
  - The Site page has a search box over names and ids.
  - Tests: `TestInventoryEntityPage`, a check in `composer_test.mjs`.
- **Step 3, the overview and the namespace map (2026-12-19).**
  - `GET /api/inventory/graph` returns the overview: one node per namespace, with its workloads, the memory they
    request (requests times replicas), its Argo CD project, and how many outside names it may reach. An edge goes
    where a network policy lets one namespace reach another, with the rule count and ports.
  - `?namespace=` returns that namespace's map. Its own things sit in columns: Argo CD, ingress, service,
    workload, volume, storage. Its peers outside it (other namespaces' workloads, outside names) form a last
    column. Images are left out; they are on each workload's page.
  - The front door draws both as SVG with a layered layout written for this (no library). In the overview, a
    namespace that may reach another sits to its left, and cycles stop after a bound. Namespaces no policy
    connects are listed below the map. Each box opens its page; a namespace's page leads with its map.
  - Tests: `TestSiteMapGraph`, a layering check in `composer_test.mjs`.
  - First look on live data: the overview ran off its frame, and a few hub namespaces (such as an ingress
    controller, monitoring and Familiar's control plane), holding a large share of the edge ends, tangled the
    layering. The maps now scale to their frame, never below 70%, and scroll past that. Namespaces
    with 8 or more edges take a "Shared" column at the right, out of the layering, their edges faint until
    hovered. The namespace map's columns are narrower.
- **Step 4, Familiar's projects and work on the entity page (2026-12-19).**
  - `GET /api/inventory/entity` gains `familiar`: the Argo CD application behind the entity (itself, the one
    that deploys it, or the one that deploys its namespace), and the project whose deploy repository names it as
    `watch_app`. The app's own project wins over the deploy repository's. It also lists the repositories, the
    last 8 builds on them, and the last 5 watched rollouts of that app. It is computed from the policy and
    records, not stored.
  - The page shows it at the top: the project, its repositories (which one deploys it), and recent builds and
    deploys, each linking to its conversation.
  - Test: `TestDeployWatch` (the link on a namespace's page).
- **Step 5, GIDEON's neighbours and what a deploy touches (2026-12-19).**
  - `GET /w/inventory/neighbors?id=&depth=1|2` gives GIDEON everything within one or two relations, each with its
    depth, capped at 200. Namespaces and images aren't walked through, and Familiar's own namespaces stay hidden
    as in every worker read. The tool is `inventory_neighbors`, in private work with `inventory.read`, like the
    other inventory tools, and `inventory_relations` now describes `reaches`.
  - `GET /api/inventory/impact?repo=|app=` (owner) works out what deploying an app touches. That is the
    namespaces its Argo CD application deploys, what runs there, who outside may reach in (so may depend on it),
    and what it may reach outside. A repository leads to its own `watch_app`, or its deploy repository's.
  - Deployment cards, and build-proposal cards for deploy repositories, show it as "What deploying this touches",
    computed from the records, with a link to the namespace's map. GIDEON's description plays no part in it.
  - Settings cards (repository settings, ADR-0021 §5) change no app, so they show no blast radius.
  - Tests: `TestInventoryWorkerReads` (neighbours), `TestDeployWatch` (impact), a worker tool-list update, a
    check in `composer_test.mjs`.
- **Follow-up (owner, 2026-12-19, from a screenshot): the maps were hard to read.** Node text is now 14 and 12
  pixels (was 12 and 10.5), and boxes are larger. A namespace's volumes and storage classes share one "Storage"
  column, so there are fewer columns to fit. Maps shrink to no less than 80% before scrolling.
- **Follow-up (owner, 2026-12-19, from a screenshot): arrows ran through boxes.** An arrow within a column (an
  app over its repository) started from a box's top and crossed it, and long arrows crossed the boxes of the
  columns they passed. `routeEdges` now routes every arrow clear of the boxes:
  - neighbouring columns: a curve across the gap;
  - skipping columns: through a row of its own in each column it crosses (the nearest free one, else a new one
    below, so maps grow downwards rather than tangle);
  - within a column: bowing into the gap on its right;
  - backward arrows: the same lanes, right to left.

  In the overview, arrows to and from the Shared column aren't drawn, since nearly every namespace has one and
  their lanes stacked the map far too tall. Each hub's box says how many it has. Tests: three routing
  checks in `composer_test.mjs`.
