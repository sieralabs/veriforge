# Platform Go persistence and queue contract

## Scope

`services/platform-go` remains usable without a database: `NewOrchestrator` keeps the existing process-local dogfood behavior. Deployments that need restart recovery use `NewPersistentOrchestrator` with an operator-owned filesystem path. The adapter writes an atomic JSON snapshot and never invents credentials or require a database.

## Lifecycle contract

- `MaxJobs` is a hard admission bound over retained records. A full queue returns `queue is full`; idempotent replay of an existing key remains safe.
- `Claim(jobID)` moves `queued -> running`, increments attempts and returns a generation token allocated from a durable orchestrator-wide sequence.
- `Complete` and `Fail` require the current generation token. The durable sequence is retained even after a job record is pruned, so reusing a job ID cannot make a stale token valid again. A stale worker receives `stale generation token` and cannot publish after restart, cancellation, retry, or job-ID reuse.
- Restart recovery converts `running` records to `queued` and increments generation. This is at-least-once execution: callers must make downstream effects idempotent.
- Retry is only allowed from `failed` and is bounded by `RetryPolicy.MaxAttempts`. Retry advances generation before a new claim.
- Cancellation is terminal from `queued` or `running`; completed and cancelled records are eligible for retention cleanup. Failed records remain until explicitly retained/retried so failure evidence is not silently discarded.
- `Retention == 0` disables cleanup. Positive retention removes terminal records at the next mutation after their `updated_at` cutoff and removes associated idempotency keys and tenant-owner records.
- Lifecycle mutations are transactional with snapshot persistence: if the snapshot write fails, the in-memory state, attempts, generation, and update time are restored so the job can be resumed or completed according to its pre-mutation state. Admission remains bounded by `MaxJobs`, but already retained backlog can still be claimed and drained if the configured limit is later lowered.

## Snapshot schema and migration proposal

The current file format is versioned and intentionally small:

```json
{
  "schema_version": 1,
  "jobs": {
    "job-1": {
      "job": {"job_id":"job-1","repository":"org/repo","commit_sha":"abcdef1","mode":"review"},
      "state":"queued",
      "attempts":0,
      "fingerprint":"sha256...",
      "generation":0,
      "updated_at":"2026-12-07T00:00:00Z"
    }
  },
  "idempotency": {"8:tenant-arequest-1":"job-1"},
  "next_generation": 1
}
```

Schema changes must be additive where possible. On a breaking change, add a migration function keyed by `schema_version`, write a new temporary file, fsync it, rename it over the old snapshot, and only then acknowledge the mutation. Unknown versions fail closed; operators should restore the prior snapshot or run an explicit offline migration. A future SQL adapter should implement the same lifecycle semantics with a jobs table, an idempotency-key unique index, a generation column, and a migration table; database availability must remain an explicit deployment choice.

## Integration points

- Wire `NewPersistentOrchestrator` from the platform service bootstrap only when a configured state path is present; retain `NewOrchestrator` for current dogfood.
- Worker code should use `Claim`, pass the returned token to `Complete`/`Fail`, and treat stale-token errors as non-publishable work.
- Expose queue-full and stale-token errors through the existing structured error envelope when HTTP worker/admin routes are added.
- This change intentionally does not alter shared JSON contracts or introduce tenant/authorization semantics; those remain deployment-boundary responsibilities.
