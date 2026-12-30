// SPDX-License-Identifier: Apache-2.0

// Package controller is the control plane's narrow, persisted assignment
// controller (design §6, ADR-0005, OD-8): one process, one writer, a clock
// passed in, every state change a transaction on the ADR-0004 database.
package controller

import "github.com/runlevel-six/familiar/controlplane/internal/history"

// State is an assignment state (design §6.1).
type State string

const (
	Queued           State = "queued"
	Deferred         State = "deferred"
	Admitted         State = "admitted"
	Running          State = "running"
	AwaitingApproval State = "awaiting_approval"
	Suspended        State = "suspended"
	Verifying        State = "verifying"
	Blocked          State = "blocked" // pending a human decision: not terminal
	Completed        State = "completed"
	Failed           State = "failed"
	Cancelled        State = "cancelled"
)

func (s State) Terminal() bool { return s == Completed || s == Failed || s == Cancelled }

// transitions is design §6.1's state diagram, plus the edges marked
// "amendment", which the spike needed (proposed in ADR-0005).
var transitions = map[State][]State{
	Queued:           {Admitted, Deferred, Cancelled, Failed /*amendment: deadline*/},
	Deferred:         {Queued, Cancelled /*amendment*/, Failed /*amendment: deadline*/},
	Admitted:         {Running, Queued /*amendment: start failed*/, Blocked /*amendment (ADR-0022): couldn't start, needs the owner*/, Cancelled /*amendment*/, Failed /*amendment: deadline*/},
	Running:          {AwaitingApproval, Suspended, Verifying, Blocked, Failed, Cancelled, Queued /*amendment: lease lost, retry*/},
	AwaitingApproval: {Queued, Blocked, Cancelled, Failed /*amendment: deadline*/},
	Suspended:        {Queued, Cancelled, Failed /*amendment: deadline*/},
	Verifying:        {Running, Completed, Failed, Queued /*amendment: correction needs a new execution*/, Cancelled /*amendment*/, Blocked /*amendment (M3): a build whose branch moved after verification*/},
	Blocked:          {Queued /*amendment: owner unblocks*/, Cancelled /*amendment*/, Failed /*amendment: deadline*/},
}

func allowed(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Schema is the controller's migration in the control plane database.
var Schema = `
CREATE TABLE IF NOT EXISTS assignments(
  id TEXT PRIMARY KEY,
  parent_id TEXT REFERENCES assignments(id),
  state TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  origin TEXT NOT NULL,                 -- owner | responsibility:<id> | parent
  objective TEXT NOT NULL DEFAULT '',   -- owner-written; never from a worker
  project TEXT NOT NULL DEFAULT '',     -- the policy project it runs under
  responsibility TEXT NOT NULL DEFAULT '',
  context_class TEXT NOT NULL DEFAULT 'restricted', -- owner-set floor of the data the assignment carries
  scope TEXT NOT NULL DEFAULT '{}',     -- owner-set task scope: {"actions":[],"resources":[],"namespaces":[]}
  dedupe_key TEXT NOT NULL DEFAULT '',
  priority INTEGER NOT NULL DEFAULT 0,
  heavy INTEGER NOT NULL DEFAULT 1,     -- needs a sandbox (admission-limited)
  attempt INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL,
  corrections INTEGER NOT NULL DEFAULT 0,
  max_corrections INTEGER NOT NULL DEFAULT 2,
  deadline_ns INTEGER NOT NULL,         -- fixed at submit: retries never extend it
  wake_ns INTEGER NOT NULL DEFAULT 0,   -- deferred: retry admission then
  not_before_ns INTEGER NOT NULL DEFAULT 0, -- queued: backoff after a lost worker or failed start
  start_failures INTEGER NOT NULL DEFAULT 0,
  budget_usd REAL NOT NULL,
  spent_usd REAL NOT NULL DEFAULT 0,
  children_reserved_usd REAL NOT NULL DEFAULT 0,
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  checkpoint TEXT NOT NULL DEFAULT '',  -- artifact digest, never raw context
  reason TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS a_state ON assignments(state, priority DESC, created_ns);
CREATE INDEX IF NOT EXISTS a_parent ON assignments(parent_id);
CREATE INDEX IF NOT EXISTS a_origin ON assignments(origin, created_ns);
-- An execution is one attempt; its rowid is the fencing token (never reused).
CREATE TABLE IF NOT EXISTS executions(
  fence INTEGER PRIMARY KEY AUTOINCREMENT,
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  attempt INTEGER NOT NULL,
  holder TEXT NOT NULL,
  lease_expires_ns INTEGER NOT NULL,
  started_ns INTEGER NOT NULL,
  ended_ns INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS e_open ON executions(assignment_id) WHERE ended_ns=0;
CREATE TABLE IF NOT EXISTS approvals(
  id TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  fingerprint TEXT NOT NULL,
  status TEXT NOT NULL,                 -- pending | approved | rejected | expired | consumed | cancelled | revoked | invalidated
  expires_ns INTEGER NOT NULL,
  decided_by TEXT NOT NULL DEFAULT '',
  consumed_by TEXT NOT NULL DEFAULT '',
  consumed_fence INTEGER NOT NULL DEFAULT 0, -- the execution that consumed it
  policy_version TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '');      -- the exact effect, as shown to the owner
CREATE INDEX IF NOT EXISTS ap_lookup ON approvals(assignment_id, fingerprint, status);
-- Outbox: an effect is recorded before it is attempted (design §6.2).
CREATE TABLE IF NOT EXISTS operations(
  id TEXT PRIMARY KEY,                  -- also the broker idempotency key
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  fence INTEGER NOT NULL,
  kind TEXT NOT NULL,
  target TEXT NOT NULL,
  artifact TEXT NOT NULL,
  retry_safe INTEGER NOT NULL,
  approval_id TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,                 -- requested | dispatched | done | failed | uncertain | cancelled | abandoned | needs_owner | conflict
  attempts INTEGER NOT NULL DEFAULT 0,
  reconcile_tries INTEGER NOT NULL DEFAULT 0,
  next_try_ns INTEGER NOT NULL DEFAULT 0,
  result TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS op_status ON operations(status, created_ns);
-- Each attempt of a logical operation, with the evidence that settled it.
CREATE TABLE IF NOT EXISTS op_attempts(
  attempt_id INTEGER PRIMARY KEY AUTOINCREMENT,
  op_id TEXT NOT NULL REFERENCES operations(id),
  n INTEGER NOT NULL,
  fence INTEGER NOT NULL,
  started_ns INTEGER NOT NULL,
  ended_ns INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT '',     -- applied | not_applied | indeterminate | conflict | unknown
  evidence TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS opa_op ON op_attempts(op_id, n);
CREATE TABLE IF NOT EXISTS triggers(
  fingerprint TEXT PRIMARY KEY,
  assignment_id TEXT NOT NULL,
  first_ns INTEGER NOT NULL,
  last_ns INTEGER NOT NULL,
  count INTEGER NOT NULL,
  cooldown_ns INTEGER NOT NULL);       -- quiet period after its assignment ends
CREATE TABLE IF NOT EXISTS events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  assignment_id TEXT NOT NULL,
  from_state TEXT NOT NULL,
  to_state TEXT NOT NULL,
  reason TEXT NOT NULL,
  at_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ev_assignment ON events(assignment_id, seq);
-- Verification results recorded by the trusted verifier (never by a worker
-- or broker); decisions read them as facts.
CREATE TABLE IF NOT EXISTS verifications(
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  artifact_digest TEXT NOT NULL,
  status TEXT NOT NULL CHECK(status IN ('passed','failed')),
  verifier TEXT NOT NULL,
  recorded_ns INTEGER NOT NULL,
  PRIMARY KEY(assignment_id, artifact_digest));
` + ArtifactsSchema + JournalSchema

// Migrations are the controller's schema changes in order, after the control
// plane's own migration 1. Schema (migration 2) is what the first deployment
// (2026-12-12) created: it is frozen, and TestMigration2Frozen pins it. Every
// later change is a new entry here, never an edit to an earlier one.
var Migrations = []string{
	Schema,        // 2: deployed 2026-12-12 (v3-m1.1)
	HistorySchema, // 3: M1.2-S2 history
	// 4: retries are bounded by lost executions, not by conversation turns
	// (found in the M1.2 in-cluster test: a fourth turn passed 3 of 3).
	`ALTER TABLE assignments ADD COLUMN failures INTEGER NOT NULL DEFAULT 0;`,
	SpendSchema,              // 5: M1.2-S4 per-operation spend reservations
	ReleaseSchema,            // 6: M1.2-S5 releases (ADR-0010) and the private-text index
	KnowledgeSchema,          // 7: M1.3 project knowledge, the site profile, model per assignment
	InventorySchema,          // 8: M2.2 the living inventory
	history.Schema,           // 9: M2.4 resource history (ADR-0008)
	EndorsementSchema,        // 10: M2.3 inventory endorsement
	history.RecollectCluster, // 11: cluster aggregates again, without finished pods' requests
	WithdrawEndedReleases,    // 12: research requests of ended runs withdrawn
	AlertsSchema,             // 13: M4.1 alerts from Alertmanager
	BuildsSchema,             // 14: M3.1 build assignments (ADR-0014)
	BuildsRuntimeSchema,      // 15: a build's runtime (the comparison) and no-PR builds
	BuildProposalsSchema,     // 16: M3.1 builds proposed in conversations
	DeploymentsSchema,        // 17: M4.3 deployments and suspensions (ADR-0016)
	SkillsSchema,             // 18: M5.1 skill and runbook registry (ADR-0017)
	BuildDiffSchema,          // 19: a build's pull-request diff, for the front door's review
	DiffInfoSchema,           // 20: a diff's whole size, hash and files beside its kept text (red-team F-1)
	BuildFollowsSchema,       // 21: a build that changes an earlier build's pull request (ADR-0014 amendment)
	ForgeWatchSchema,         // 22: what the watcher last saw of each build's pull request (ADR-0021 §2)
	ThreadProposalsSchema,    // 23: next steps GIDEON proposes; release watches (ADR-0021 §4–§6)
	DeployWatchSchema,        // 24: the Watch tier's rollouts (ADR-0021 §7)
	BuildRetrySchema,         // 25: a build that retries a failed one, in its thread
	WorkTimeSchema,           // 26: work time apart from the approval's lifetime (ADR-0022 §2)
	SeenSchema,               // 27: when the owner last looked at each conversation (ADR-0023 §2)
	DeployOutcomeSchema,      // 28: how a watched rollout ended, for the Deployments page
	PushSchema,               // 29: phone notifications: subscriptions and what was sent (ADR-0023 §6)
	AccessSchema,             // 30: a conversation asking to see another project (ADR-0025)
	ModelChoiceSchema,        // 31: which version of each model class new work uses (ADR-0026)
	ReviewSchema,             // 32: the review of each candidate a build offered (ADR-0027)
	BuildEffortSchema,        // 33: how hard a build's model works at first (ADR-0028)
}

// DeployOutcomeSchema: how each watched rollout (ADR-0021 §7) ended, so the
// Deployments page lists them beside the deploys Familiar carries out. Rows
// already done and healthy were deployed; the others can't be told apart.
var DeployOutcomeSchema = `
ALTER TABLE deploy_watch ADD COLUMN outcome TEXT NOT NULL DEFAULT '';
UPDATE deploy_watch SET outcome='deployed' WHERE done=1 AND healthy_since_ns>0;
UPDATE deploy_watch SET outcome='ended' WHERE done=1 AND outcome='';
`

// SeenSchema: when the owner last had each conversation open, so the recap
// ("since you were last here") is the same on every device (ADR-0023 §2).
var SeenSchema = `
CREATE TABLE IF NOT EXISTS seen(
  assignment_id TEXT PRIMARY KEY REFERENCES assignments(id),
  seen_ns INTEGER NOT NULL);
`

// WorkTimeSchema: a build's work time counts only while it holds compute
// (admitted or running), apart from deadline_ns, which is now the approval's
// lifetime (ADR-0022 §2). work_limit_ns 0 means no work-time limit.
var WorkTimeSchema = `
ALTER TABLE assignments ADD COLUMN work_limit_ns INTEGER NOT NULL DEFAULT 0;
ALTER TABLE assignments ADD COLUMN work_used_ns INTEGER NOT NULL DEFAULT 0;
ALTER TABLE assignments ADD COLUMN active_since_ns INTEGER NOT NULL DEFAULT 0;
`
