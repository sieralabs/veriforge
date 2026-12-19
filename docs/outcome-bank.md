# Veriforge Outcome Bank v1

The **Outcome Bank** tracks real-world developer dispositions of Veriforge review findings (`accepted`, `fixed`, `rejected`, `false_positive`, `ignored`) using metadata-only records. It powers live public aggregate quality metrics and an opt-in, bounded learning loop for hint ranking.

## Privacy & Zero-Code Invariant

Outcome records **never store source code, diffs, file paths, finding prose, raw repository names, or raw user identifiers**.

- `finding_fingerprint`: 64-character lowercase SHA-256 hex digest identifying the finding.
- `actor_hash`: 64-character lowercase SHA-256 hex digest scoped to the authenticated account/tenant/installation (and optional repository name, hashed server-side before storage).
- API request decoding uses strict `DisallowUnknownFields` and an 8 KiB body cap, rejecting any payload containing code, diff, or unknown keys.
- Formal JSON Schema: [`contracts/outcome-record.schema.json`](../contracts/outcome-record.schema.json).

## Schema (v1)

| Field | Type | Constraints |
|---|---|---|
| `version` | integer | `1` |
| `id` | string | `out-<24-hex>` |
| `finding_fingerprint` | string | 64-char lowercase hex SHA-256 |
| `outcome` | enum | `accepted \| fixed \| rejected \| false_positive \| ignored` |
| `pattern_ids` | string[] (optional) | Up to 10 unique `pb-*` / `sb-*` hint pattern IDs |
| `category` | enum | `concurrency \| error-handling \| security \| resource-lifecycle \| api-contract \| ui-state \| data-integrity \| uncategorized` |
| `language` | enum | `Go \| Rust \| TypeScript \| JavaScript \| Python \| PHP \| Gno \| Markdown \| CSS \| TOML \| YAML \| Other` |
| `actor_hash` | string | 64-char lowercase hex SHA-256 |
| `timestamp` | string | RFC 3339 UTC timestamp |
| `source` | enum | `github_app \| cli \| mcp \| dashboard \| api \| bounty \| seed_dogfood` |

Repeated submissions for the same `(finding_fingerprint, actor_hash)` update the existing outcome in place rather than inflating aggregate counts.

## Durable Persistence & Retention Policy

- **Storage path**: configured via `VERIFORGE_OUTCOME_BANK_PATH`, defaulting to `<VERIFORGE_EVAL_DATASET_DIR>/outcome-bank/outcome-bank.json` when `VERIFORGE_EVAL_DATASET_DIR` is set (matching `platform-state.json` durability across container recreates without placing files in the root eval-dataset entry scan directory).
- **File safety**: atomic temp-file write + `fsync` + `0600` permissions + directory sync; symlinks are rejected.
- **Fail-open for reviews**: any outcome-store I/O or weight lookup error fails open so code review jobs are never blocked or degraded.
- **Retention**:
  - **Raw outcome records**: retained for **90 days** (`VERIFORGE_OUTCOME_RAW_RETENTION_DAYS`, default `90`, capped at 50,000 raw records). Older raw records are pruned and folded into counts-only monthly rollups (`YYYY-MM`).
  - **Monthly aggregate rollups**: retained for **24 months** (`VERIFORGE_OUTCOME_AGGREGATE_RETENTION_MONTHS`, default `24`). Buckets older than 24 months are pruned automatically.

## Endpoints

### `POST /v1/outcomes` (Authenticated)

Records or updates a finding outcome. Accepts any of:

1. **Personal API key**: `Authorization: Bearer vf_live_...` (requires `review` scope).
2. **Dashboard session cookie**: `veriforge_session` (same-origin CSRF enforced).
3. **Platform bearer token**: `Authorization: Bearer <token>` configured in `VERIFORGE_PLATFORM_AUTH_IDENTITIES`.

Unauthenticated calls return `401 Unauthorized`. Callers may submit either `finding_fingerprint` directly or `job_id` + `finding_index` (in which case the platform hashes the finding server-side and auto-attaches language and injected `bug_bank` pattern IDs without storing any finding text).

Rate limited per authenticated actor (default `120/hour`, configurable via `VERIFORGE_OUTCOME_RATE_LIMIT` and `VERIFORGE_OUTCOME_RATE_WINDOW`, reusing the platform allowlist).

### `POST /v1/outcomes/bounty` (Authenticated, Metadata-Only)

Records bug-bounty program dispositions with `source: "bounty"` and optional
`pattern_ids` (up to 10 `pb-*`/`sb-*` IDs) or automatic enrichment from an
`audit-*` job + `finding_id`/`finding_index`. Bounty dispositions map onto the
canonical schema without distorting acceptance rate:

- `resolved` -> `fixed` (confirmed valid and remediated)
- `duplicate` -> `ignored` (valid finding already reported; neutral in acceptance rate)
- `rejected` -> `rejected` (declined by program)
- `false_positive` -> `false_positive`

No source code, diffs, or finding text is ever accepted or stored; only
aggregates (`by_source.bounty`, `by_outcome`, `by_category`, `by_language`) are
exposed in public stats. See [bounty-workflow.md](bounty-workflow.md).

### GitHub App Verified Path (`POST /v1/webhooks/github-app`)

On HMAC-SHA256-verified `issue_comment` and `pull_request_review_comment` (`action: created`, non-bot sender) deliveries for pull requests, a comment whose first line matches:

```text
/veriforge outcome <accepted|fixed|rejected|false_positive|ignored> [fingerprint=<64-hex>] [category=<cat>] [language=<lang>] [patterns=<id1,id2>]
```

records an outcome with `source: "github_app"` and an installation+repository `actor_hash`. The comment body is never persisted. Comments without this command prefix continue to return the standard `ignored` webhook response.

> **Honest limitation (v1)**: Automatic fixed-finding inference from follow-up PR commits is not yet implemented; GitHub App outcomes in v1 require explicit `/veriforge outcome ...` commands.

### `GET /v1/open/outcome-stats` (Public, Aggregate-Only)

Returns live aggregate counts (`total`, `decided_total`, `acceptance_rate`, `by_outcome`, `by_category`, `by_language`, `by_source`, `weighted_patterns`, `weights_enabled`, `retention_policy`, `updated_at`) with `Cache-Control: no-store`. Also surfaced as `outcome_bank` in `GET /v1/open/bank-stats` alongside `bug_bank` and `security_bank`.

`acceptance_rate` is computed over decided outcomes only: `(accepted + fixed) / (accepted + fixed + rejected + false_positive)`, excluding `ignored`.

## Learning Loop v1 (Flag-Gated, Default OFF)

- Controlled by `VERIFORGE_OUTCOME_WEIGHTS_ENABLED` (**default `false` / OFF**).
- Computes a damped, strictly clamped multiplier in **`[0.75, 1.25]`** per pattern ID:
  - Positive signals: `fixed` (`+1.2`), `accepted` (`+1.0`).
  - Negative signals: `false_positive` (`-1.2`), `rejected` (`-0.8`).
  - Neutral: `ignored` (`0.0`).
  - Minimum sample threshold: **5 decided outcomes** (`VERIFORGE_OUTCOME_WEIGHT_MIN_SAMPLES`, default `5`); patterns below this threshold stay neutral (`1.0`).
- Applied only to already-floor-filtered production Bug Patterns Bank candidates during hint ranking. Similarity floors are checked before weighting so irrelevant hints cannot bypass the floor.
- **Held-out & measurement banks are never touched or injected.**
- **Current production flag state**: `OFF` (`false`) because initial dogfood history has 3 outcomes linked to pattern IDs (below the 5-sample minimum); enabling awaits measured held-out verification once live pattern-linked outcomes accumulate.

## Dogfood Seed (`seed_dogfood`)

Outcome Bank v1 ships with **45 verifiable dogfood outcomes** (`38 fixed`, `7 false_positive`, 84.44% acceptance rate across Go, TypeScript, and Python) extracted strictly from documented Veriforge self-review runs recorded in `RUNBOOK.md`. No synthetic or invented outcomes are included.
