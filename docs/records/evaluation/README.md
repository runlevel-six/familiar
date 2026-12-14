# Familiar v3 — evaluation records

Test plans, experiments and sanitized results. Site-specific measurements live in the private
record (`local/docs/v3/`), referenced here by file name only.

- [m0-baseline.md](m0-baseline.md): M0.1 inventory of v2, reuse map, baseline test results (T-01)
- [experiments.md](experiments.md): E-01 – E-08 status, baseline evidence, order
- [e02-policy.md](e02-policy.md): E-02 results (policy contract, CEL vs Go predicates)
- [e06-model-gateway.md](e06-model-gateway.md): E-06 results (keep model-gate; spend reservation, concurrency)
- [e05-storage.md](e05-storage.md): E-05 results (SQLite drivers vs file store vs PostgreSQL; crash, migration, backup)
- [e01-runtime.md](e01-runtime.md): E-01 results (Goose vs Pydantic AI on identical tasks; durable approvals)
- [e08-ui.md](e08-ui.md): E-08 results (evolve sanctum; reuse map, gaps)
- [e07-rightsizing.md](e07-rightsizing.md): E-07 results (method, T-19 fixtures, 14-day read-only run)
- [e03-durable-execution.md](e03-durable-execution.md): E-03 results (narrow controller vs Temporal/Restate; crash, approvals, fencing, outbox)
