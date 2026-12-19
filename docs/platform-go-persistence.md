# Platform Go persistence and queue contract

## Scope

`services/platform-go` supports two explicit queue backends. `NewOrchestrator` is process-local and bounded by the configured tenant admission quota at HTTP boundaries; it is suitable for dogfood and readiness/integration harnesses but loses queued state on process exit. Deployments that need restart recovery use `NewPersistentOrchestrator` with an operator-owned filesystem path. The adapter writes an atomic JSON snapshot and never invents credentials or requires a database. Immutable source excerpts for each admission are stored once as independent files below a contents directory next to the snapshot (for example `lifecycle.json.contents/` alongside `lifecycle.json`), so admitting one job does not rewrite excerpts retained for other jobs and lifecycle-only changes such as claim, complete, and cancel never rewrite retained excerpts.

## Lifecycle contract

- `MaxJobs` and the retained-content byte cap (`VERIFORGE_PLATFORM_MAX_CONTENT_BYTES`, default 128 MiB) bound retained records for both backends with prune-before-reject admission: under capacity pressure the oldest terminal records are evicted first (public admissions may only evict public terminal records), and admission is refused with `lifecycle_capacity_exceeded` plus operator guidance only when no terminal record can make room. Queued, running, retryable-failed, wait-pinned, and durability-pending records are never evicted. Idempotent replay of an existing key remains safe.
- Every configured HTTP submission path, including native GitHub webhooks, reserves the same authenticated/configured tenant quota before admission. A missing webhook tenant binding or exhausted quota fails closed with `403`; no webhook path bypasses admission or creates an unbounded queue. Reservation is rolled back if queue persistence or submission fails.
- `Claim(jobID)` moves `queued -> running`, increments attempts and returns a generation token.
- `Complete` and `Fail` require the current generation token. A stale worker receives `stale generation token` and cannot publish after restart, cancellation, or retry.
- Restart recovery converts `running` records to `queued` and increments generation. This is at-least-once execution: callers must make downstream effects idempotent.
- Retry is only allowed from `failed` and is bounded by `RetryPolicy.MaxAttempts`. Retry advances generation before a new claim.
- Cancellation is terminal from `queued` or `running`; completed, cancelled, and exhausted-failed (retries spent) records are eligible for retention cleanup in both backends. Retryable failed, queued, and running records are protected so accepted work and failure evidence are not silently discarded.
- Durable retention defaults to `24h` (`VERIFORGE_PLATFORM_RETENTION`); an explicit `0` disables age-based cleanup. Positive retention removes terminal records on access and mutation after their `updated_at` cutoff; terminal public open-review records whose archive the recorder has not yet acknowledged are protected from both retention and capacity eviction so archive recovery survives restarts and removes associated idempotency keys and tenant-owner records. Storage usage (jobs, retained bytes, caps, effective retention) and an 80%-of-cap warning are exposed as `storage` on `/healthz`, `/readyz`, and `/metrics`, and logged once per warning-threshold crossing and on each capacity eviction.

## Snapshot schema and migration proposal

The current file format is versioned and intentionally small:

```json
{
  "schema_version": 4,
  "jobs": {
    "job-1": {
      "job": {"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},
      "state":"queued",
      "attempts":0,
      "fingerprint":"sha256...",
      "generation":0,
      "updated_at":"2026-12-07T00:00:00Z",
      "has_contents": false
    }
  },
  "idempotency": {"request-1":"job-1"}
}
```

Schema version 3 records `has_contents` per job and stores excerpts as independent immutable per-admission entries. Each entry is made durable before the snapshot references it; entries whose snapshot references have been removed are deleted only after that replacement snapshot is durable. Schema 1 snapshots (excerpts embedded in each record) and schema 2 snapshots (excerpts in the legacy monolithic `lifecycle.contents.json` sidecar) still load: their referenced excerpts are rewritten as independent entries, the snapshot is rewritten as version 3 at load time, and the legacy sidecar is removed when that migration owns it. A leftover sidecar after a restart is retained because its file name can collide with another store's snapshot path. Snapshot replacement and owned legacy-sidecar removal are serialized with an advisory lock on the containing directory, and removal is limited to the exact validated sidecar inode so a same-named snapshot cannot be mistaken for migration data; use a local filesystem that supports directory `flock` semantics. Schema 4 adds durable open-review input metadata while retaining the schema 3 excerpt layout. Versions 1 through 4 are accepted; newer or unknown versions fail closed.

Schema changes must be additive where possible. On a breaking change, add a migration function keyed by `schema_version`, write a new temporary file, fsync it, rename it over the old snapshot, and only then acknowledge the mutation. Unknown versions fail closed; operators should restore the prior snapshot or run an explicit offline migration. Before upgrading, back up the snapshot together with its matching excerpt storage: the legacy `.contents.json` sidecar for schema 2 or the `.contents/` entry directory for schema 3 or later, and restore those files as a pair during rollback. Rolling a schema 4 store back to a schema 3 binary requires that pre-upgrade backup pair; there is no state-preserving downgrade, so admissions, completions, and cancellations acknowledged after the backup must be treated as lost and reconciled externally. A future SQL adapter should implement the same lifecycle semantics with a jobs table, an idempotency-key unique index, a generation column, and a migration table; database availability must remain an explicit deployment choice.

## Integration points

- Production bootstrap wires `NewPersistentOrchestrator` when `VERIFORGE_PLATFORM_STATE_PATH` is set (or defaults it into `VERIFORGE_EVAL_DATASET_DIR`); `VERIFORGE_PLATFORM_MAX_JOBS` (default `1000`), `VERIFORGE_PLATFORM_MAX_CONTENT_BYTES` (default `134217728`), and `VERIFORGE_PLATFORM_RETENTION` (a Go duration, default `24h`, explicit `0` disables cleanup) tune the file-backed queue. The Outcome Bank store (90-day raw / 24-month aggregate retention, 50,000 raw-record cap) and the open-review budget state (charges pruned after 24h) already ship bounded defaults and need no operator tuning. Without the explicit state path, startup uses `NewOrchestrator` and retains the process-local queue for dogfood compatibility. `VERIFORGE_PLATFORM_QUOTA_PER_TENANT` (default `100`) applies to both backends and to both authenticated API and configured webhook admission.
- Worker code should use `Claim`, pass the returned token to `Complete`/`Fail`, and treat stale-token errors as non-publishable work.
- The repository exposes the orchestrator lifecycle contract but does not ship a worker/consumer. Deployments must provide a consumer that claims queued jobs and reports terminal state using the generation token; `202` means admitted (`queued`), not executed.
- Expose queue-full and stale-token errors through the existing structured error envelope when HTTP worker/admin routes are added. Authentication, repository allowlisting, webhook tenant binding, and quota exhaustion remain fail-closed deployment configuration requirements; they are enforced before queue admission rather than delegated to an unbounded downstream queue.
