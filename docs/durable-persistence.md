# Durable persistence and queue contract

The Go platform can persist review jobs when `VERIFORGE_JOB_STORE` is set to a filesystem path. The initial deployment contract is a single-writer, versioned JSON database with atomic temp-file replacement (`fsync` then rename), mode `0600`, and a parent directory mode `0700`. It is deliberately not a multi-instance database; a deployment that needs concurrent writers must provide a transactional database adapter before enabling multiple platform writers.

## Schema and migration

The root document has `schema_version`, `jobs`, and `idempotency` fields. Version `1` is the current schema. Each job stores the complete review request, `state`, `attempts`, a SHA-256 request fingerprint, and UTC `created_at`/`updated_at` timestamps. The idempotency map stores `Idempotency-Key -> job_id`. Unknown schema versions fail closed at startup; migrations must be implemented as an explicit versioned code change rather than silently guessing fields.

The write contract is: validate the request, update the in-memory state under the orchestrator mutex, write a complete new snapshot to a unique temporary file, flush it, and atomically replace the configured path. A failed write returns an error and does not report a successful submission or transition.

## Queue and recovery semantics

`ClaimNext` claims the oldest queued job and changes it to `running` while incrementing `attempts`. A process restart converts every persisted `running` job back to `queued`, making interrupted work recoverable without fabricating completion. Retry is allowed only from `failed` and only while `attempts < MaxAttempts`. Cancellation is terminal and is persisted. Replaying the same idempotency key and identical request returns the original job; reusing it with a different request is a conflict, including after restart.

Terminal jobs (`completed`, `failed`, and `cancelled`) may be removed with `Retain(now, maxAge)`. Removal also removes idempotency entries whose jobs no longer exist. Operators must choose and document a retention period appropriate to provenance and privacy requirements.

## Backup and restore evidence

The store package exposes backup/restore as validated snapshot copies. The deterministic test `TestDurableStoreCancellationRetentionAndBackupRestore` creates a cancelled job, backs up the schema-versioned snapshot, restores it to a new path, reopens it, verifies the terminal state, and verifies retention deletion. This is evidence of application-level round-trip correctness, not a production backup guarantee; production backups must additionally use encrypted, access-controlled, versioned storage and periodic restore drills.
