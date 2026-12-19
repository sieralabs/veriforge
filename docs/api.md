# API reference

Veriforge exposes three HTTP services. They share the JSON Schemas in
`contracts/` and never share implementation code.

| Service | Base URL (local) | Auth |
| --- | --- | --- |
| Platform | `http://127.0.0.1:8080` | Bearer token + `X-Veriforge-Tenant` header |
| AI service | `http://127.0.0.1:8090` | None — internal network only |
| Security gateway | `http://127.0.0.1:8091` | Bearer token (admin endpoints: admin token) |

Platform requests require `Authorization: Bearer <token>` and
`X-Veriforge-Tenant: <tenant_id>`; the token's identity must be bound to the
job's `repository`, otherwise the request is rejected. The AI service has no
built-in auth — keep it on loopback or an internal network, as the Compose
file does.

## Endpoints

| Service | Method and path | Auth | Purpose |
| --- | --- | --- | --- |
| Platform | `GET /healthz`, `GET /readyz`, `GET /metrics` | No | Liveness, readiness (`ready`), JSON metrics snapshot |
| Platform | `POST /v1/open/reviews` | No | Submit a public GitHub PR URL or unified diff for open review; no account or token |
| Platform | `GET /v1/open/reviews/{job_id}` | No | Current open `open-review-result`, or structured `404` |
| Platform | `POST /v1/open/bug-reports` | No | Submit an unauthenticated bug report (`201 Created`, `status: "received"`) |
| Platform | `GET /v1/open/bug-reports/{id}` | No | Fetch a persisted bug report by ID, or structured `404` |
| Platform | `POST /v1/open/coding/turns` | No | Submit a stateless conversational coding turn; returns `202` with pollable `job_id` |
| Platform | `GET /v1/open/coding/turns/{job_id}` | No | Poll coding turn status (`queued`/`running`/`completed`/`failed`), or structured `404` |
| Platform | `POST /v1/open/coding/run` | No | Synchronously execute validated Python/Node files in an isolated E2B sandbox |
| Platform | `POST /v1/audits` | API key, Bearer, or session | Submit a repository/plugin bundle for full-codebase audit mode (see [audit-mode.md](audit-mode.md)) |
| Platform | `GET /v1/audits/{job_id}` | API key, Bearer, or session | Poll/fetch full-codebase `audit-result` with surface map, risk-ranked findings, and truncation metadata |
| Platform | `POST /v1/audits/{job_id}/prove` | API key, Bearer, or session | Generate and execute a finding PoC exclusively inside an isolated E2B sandbox (see [poc-prover.md](poc-prover.md)) |
| Platform | `POST /v1/audits/dedupe` | API key, Bearer, or session | Read-only pre-submit duplicate check against public OSV.dev advisories/CVEs (see [bounty-workflow.md](bounty-workflow.md)) |
| Platform | `POST /v1/outcomes/bounty` | API key, Bearer, or session | Record metadata-only bounty outcomes (`resolved`, `duplicate`, `rejected`, `false_positive`) with pattern IDs (see [bounty-workflow.md](bounty-workflow.md)) |
| Platform | `POST /v1/reviews` | Bearer + tenant | Submit a review job; `202` queued, `200` on idempotent replay |
| Platform | `GET /v1/reviews/{job_id}` | Bearer + tenant | Current `review-result`, or structured `404` |
| Platform | `POST /v1/reviews/{job_id}/cancel` | Bearer + tenant | Cancel a job |
| Platform | `POST /v1/webhooks/github` | HMAC signature | GitHub webhook intake (see [github-webhooks.md](github-webhooks.md)) |
| AI | `GET /healthz` | No | Liveness |
| AI | `POST /v1/analyze` | No (internal only) | Analyze a review job; returns the `review-result` shape |
| AI | `POST /v1/code` | No (internal only) | Run a single coding-agent turn against the configured model; `503` when unconfigured |
| Security | `GET /healthz` | No | Liveness |
| Security | `POST /v1/validate` | Bearer | Check one exact command string against the allowlist |
| Security | `POST /v1/scan` | Bearer | Scan source text with 21 deterministic security pattern rules |
| Security | `POST /v1/admin/token/rotate`, `/revoke`, `/reload` | Admin Bearer | Token administration (no token material returned) |
| Dashboard (nginx) | `GET /healthz` | No | Static-host liveness in the Compose image |

Matched routes return structured JSON errors, with two exceptions: an
unmatched platform route returns the Go mux's plain-text 404, and a matched
security-gateway request that exceeds five seconds returns an empty `408`
body. Clients should not parse every error body as JSON. Resources are bounded:
request-size caps, content limits (at most 50 files and 2,000,000 characters
in total; single-call jobs stay capped at 200,000 characters per file and
400,000 in total, and an oversized input is split automatically into review
chunks of at most 400,000 characters each — the split must fit at most 20
chunks, so both limits are checked independently and a public PR or diff
input is truncated until both hold), timeouts, and a tenant quota (100
submissions by default).

## Open public review

`POST /v1/open/reviews` is the unauthenticated agent entry point. It accepts
exactly one input in `contracts/open-review-request.schema.json`:

```json
{"pull_request_url":"https://github.com/owner/repo/pull/123"}
```

or:

```json
{"diff":"diff --git a/main.go b/main.go\n..."}
```

No bearer token, tenant header, account, API key, signup, or approval flow is
used. Abuse protection is layered, because a per-IP limit alone does not
bound total model spend when an attacker rotates source IPs:

- **Per-IP rate limit:** a sliding window of 30 submissions per hour by
  default (`VERIFORGE_OPEN_RATE_LIMIT_PER_IP` and `VERIFORGE_OPEN_RATE_WINDOW`).
  Responses and the standard `RateLimit-*` headers carry the remaining
  per-IP budget. Exhaustion returns `429` with code `rate_limited`.
- **Global anonymous budget:** all unauthenticated submissions share one
  hourly cap (default 60, `VERIFORGE_OPEN_BUDGET_HOURLY`) and one daily cap
  (default 300, `VERIFORGE_OPEN_BUDGET_DAILY`), regardless of source IP.
  Charges are reserved at admission and refunded when a submission never
  becomes a new review job (invalid body, preparation failure, duplicate of
  an existing job); a charge stands once a job is admitted. Responses carry
  `X-Veriforge-Open-Budget-Hourly-Limit`/`-Remaining` and
  `X-Veriforge-Open-Budget-Daily-Limit`/`-Remaining` headers, and metering
  records the remaining budget per admitted anonymous review. Exhaustion
  returns `429` with code `open_budget_exhausted_hourly` or
  `open_budget_exhausted_daily`, a `Retry-After` header, and a message
  pointing at sign-in/API keys. Setting a cap to `0` disables that cap.
- **Anonymous concurrency caps:** at most 8 anonymous reviews in flight
  globally (`VERIFORGE_OPEN_BUDGET_GLOBAL_CONCURRENCY`) and 2 per IP
  (`VERIFORGE_OPEN_BUDGET_PER_IP_CONCURRENCY`), counting preparation,
  queued, and running jobs until they reach a terminal state. Saturation
  returns `429` with code `open_concurrency_limit` and `Retry-After: 30`.

Authenticated API-key requests bypass the global anonymous budget and
concurrency caps (they keep the per-IP limit and their monthly plan quota).
The GitHub App path does not enter this endpoint and keeps its own per-hour
cap. `VERIFORGE_RATE_LIMIT_ALLOWLIST` accepts comma-separated IPs, CIDRs,
and the token `localhost`; matching clients bypass the public limiter and
the anonymous budget and receive `rate_limit.unlimited: true`. When unset
it contains `159.89.197.202,localhost`. Invalid entries are ignored.

Honest limitations: the per-IP limiter is process-local. The global budget
persists charge timestamps atomically (mode `0600`) when
`VERIFORGE_OPEN_BUDGET_STATE_PATH` is set — staging Compose sets it inside
the persistent dataset volume, so the caps survive container recreates —
and is process-local otherwise (a restart resets it; local development
only). A corrupt or unwritable state file fails closed for anonymous
requests with `503 open_budget_unavailable` instead of silently resetting
the budget; authenticated traffic is unaffected. In-flight concurrency is
always process-local, so after a restart, jobs resumed from durable state
are not counted until they finish. The budget bounds the *number* of
anonymous reviews, not the cost of each one: a single admitted review can
still use the full chunked content budget. No proof-of-work or
Turnstile-style challenge is required, deliberately, because it would
break the no-signup CLI/API/demo flow; a challenge token can later raise a
caller's share of the same global budget, never replace the global cap.
Independently of admission control, input preparation uses a small bounded
worker pool (`VERIFORGE_OPEN_PREPARATION_CONCURRENCY`, default four, maximum
32) so concurrent public GitHub downloads cannot exhaust memory; saturation
returns retryable `503` responses rather than queueing unbounded work.

Submitted excerpts are analyzed by the deployment's configured reviewer backend
so the service can produce findings. Callers must not paste secrets or code
they are not authorized to submit for review; the open endpoint cannot verify
source ownership or transfer approval. Public pull-request input is fetched
only from public GitHub locations, while pasted diffs are caller-supplied.

For a public GitHub pull request URL the platform resolves the head SHA from
GitHub's public upload-pack refs endpoint, downloads the public `.diff`, and
fetches changed text files from `raw.githubusercontent.com` at that head. It
reviews at most the chunked content budget: 50 files and 2,000,000
characters in total, split automatically into review chunks of at most
400,000 characters each with at most 20 chunks (both limits are enforced
independently, so oversized inputs are truncated until both hold); truncated
inputs are reported
in the response metadata. Only fixed GitHub hosts are contacted, including the patch-diff redirect target used for public pull request diffs and `api.github.com` for public comparator comments; redirects to any other host are rejected.

### Truncation is a partial review, never a full review

The review limits are plain: **at most 50 files, 2,000,000 characters in
total, and 20 chunks** per review. Authenticated submissions that exceed
them are rejected. Public pull-request/diff inputs (open review and the
GitHub App) are trimmed from the tail until the limits hold — and that trim
is always explicit:

- Every open review response carries a `truncation` object (also on the
  authenticated job result), with `truncated`/`partial`, the `reasons`
  (`file_limit`, `character_limit`, `chunk_limit`,
  `reconstruction_limit`, `content_unavailable`, or `unknown` for legacy
  jobs), the `limits`, received-versus-reviewed counts for files,
  characters, and chunks, dropped/partial file names (capped at 50 names
  each, with `*_omitted` counters), and a plain-language `summary`.
  `received_counts_are_lower_bounds` is true when some received files were
  never fetched or reconstructed, so character/chunk received counts are
  lower bounds; `files_received` stays exact.
- When `truncation.partial` is true, the review is **partial**: findings
  cover only the reviewed portion. No findings in the reviewed portion is
  not proof the dropped portion is clean, and no surface may present the
  result as a full or clean review. The first warning is the partial-review
  summary, `coverage.complete` is false, the dashboard shows a hard
  partial-review banner, the CLI prints a `PARTIAL REVIEW` warning, and the
  GitHub App comment leads with the same warning plus dropped file names.
- Under the limits, `truncation.truncated` and `truncation.partial` are
  false, `reasons` is empty, and no truncation warning is shown.

By default the POST waits up to ten minutes for a terminal result
(`VERIFORGE_OPEN_REVIEW_WAIT_TIMEOUT`, capped at fifteen minutes; a request
`wait_seconds` can lower the configured wait up to the request schema maximum). Set `"wait":false` to receive `202 Accepted`
immediately and poll `GET /v1/open/reviews/{job_id}`. A timeout or explicit
non-waiting submission also returns `202` with the poll location. Requests
that enter through the public Cloudflare listener always use this pollable
non-waiting behavior after preparation so the edge cannot time out before the
caller receives a job ID; operator and direct deployments keep the synchronous
wait behavior. When durable open-review recording is enabled, polling can
still return a terminal recorded result after the in-memory lifecycle entry is
evicted. Responses
follow `contracts/open-review-result.schema.json` and include `findings`,
`model_status`, repository/pull-request metadata, truncation metadata, and
rate-limit metadata.

Every accepted open review is recorded after the terminal worker state is
committed. Records live in `VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR` (default
`/var/lib/veriforge/eval-dataset/open-reviews`) as one JSON document per
deterministic job and follow `contracts/open-review-recording.schema.json`.
For public pull requests, the platform separately fetches public CodeRabbit
review comments from the GitHub REST API and stores them in the same record
for offline comparison. Repeating a submission while that deterministic job is
still queued or running returns the in-flight admission; repeating it after a
terminal state starts a new admission once synchronous waiters have read that
terminal result. The replacement then refreshes the record with the latest
findings and comparator fetch. While that replacement is still running, the
prior terminal record remains available as a crash fallback; the completed
replacement supersedes it. An empty comparator result is retried once after two
minutes because CodeRabbit often finishes after the local review. Current-head CodeRabbit comments that the reviewed model
did not cover are also promoted into the eval bug bank as candidate entries.
Recording is downstream of review execution; recorded
comparator output is never injected into the reviewer prompt or used to alter
the response. Because admission is public, storage is bounded: individual
records are capped at 4 MiB, the directory keeps at most 10,000 records, and
`VERIFORGE_OPEN_REVIEW_RECORDINGS_MAX_BYTES` bounds total bytes (256 MiB by
default). When a cap is exceeded, the oldest recordings are evicted first.

Example:

```bash
curl -s -X POST http://127.0.0.1:8080/v1/open/reviews \
  -H 'Content-Type: application/json' \
  -d '{"pull_request_url":"https://github.com/veriforgeai/veriforge/pull/58","wait_seconds":600}'
```

In the staging Compose topology the dashboard nginx service proxies the
same-origin API routes to the internal platform: `/v1/open/*`, `/v1/auth/*`,
`/v1/me/*`, `/v1/outcomes`, `/v1/missed-findings`, and the GitHub App
(`/v1/webhooks/github-app`) and billing (`/v1/webhooks/dodo`) webhook
endpoints. Operator port `8080` uses the normal
host-proxy `X-Forwarded-For` chain. Public ingress port `8081` uses the
Cloudflare edge-authenticated client address plus one canonical trusted ingress
entry, so the platform can use the same trusted proxy count of one for both
listeners. Port `8081` also marks requests as public ingress; the platform
then returns pollable non-waiting submissions instead of holding them open
beyond Cloudflare's edge timeout. The platform trusts that chain only because
Compose does not
host-publish the platform port; it selects the caller from the right side of
the chain. Set `VERIFORGE_OPEN_TRUSTED_PROXY_COUNT` to the exact trusted hop
count and never higher, or client-supplied forwarding entries can be trusted.
Authenticated `/v1/reviews` routes are not proxied by the dashboard. The
static `/review` page uses these same-origin routes directly.

### SDK, MCP, and CLI access

The `sdk/` workspace contains `@sieralabsveriforge/sdk`, a typed TypeScript
client for the open endpoints. The `mcp/` workspace contains
`@sieralabsveriforge/mcp`, a stdio MCP server exposing
`veriforge_review_pull_request`, `veriforge_review_diff`,
`veriforge_get_review`, and `veriforge_report_bug` to MCP-capable agents. The
`cli/` workspace contains `@sieralabsveriforge/cli`, a terminal CLI whose
`veriforge review` command reviews local uncommitted changes (default), staged
changes (`--staged`), committed changes (`--committed [ref]`), or the working
tree against a ref (`--base <ref>`), prints findings, and exits 0/1/2 for
scripting, and whose `veriforge report-bug` command submits bug reports to
`/v1/open/bug-reports`. None of the packages uses an API key or account
credential. All default to the public service at `https://veriforge.sieralabs.com` and
accept `VERIFORGE_BASE_URL` to target another deployment or reverse proxy (the
CLI's `--base-url` flag wins over the environment). Remote base URLs must use
HTTPS; plaintext HTTP is loopback-only. See `sdk/README.md`,
`mcp/README.md`, and `cli/README.md` for client configuration.

## Open bug reports

`POST /v1/open/bug-reports` and `GET /v1/open/bug-reports/{id}` accept and serve
unauthenticated bug reports (no API key or account required). They share the
open-review per-IP sliding-window rate limiter, `RateLimit-*` headers,
trusted-proxy handling, and `VERIFORGE_RATE_LIMIT_ALLOWLIST` rules.

### `POST /v1/open/bug-reports`

Request body (maximum 64 KiB; unknown fields and trailing JSON are rejected):

```json
{
  "title": "Missed null dereference in parser",
  "description": "Empty input causes nil dereference in parseHeader.",
  "category": "missed-bug",
  "review_id": "open-0123456789abcdef01234567",
  "repo": "owner/repo",
  "url": "https://github.com/owner/repo/pull/42",
  "contact": "dev@example.com"
}
```

Validation and caps:

- `title` (required): non-empty after trimming, max 200 characters, no NUL bytes.
- `description` (required): non-empty after trimming, max 10,000 characters, no NUL bytes.
- `category` (optional): one of `missed-bug`, `false-positive`, `product-bug`, or `other` (default `other`).
- `review_id` (optional): max 128 characters, no NUL bytes.
- `repo` (optional): max 256 characters, no NUL bytes.
- `url` (optional): max 2,048 characters, valid `http` or `https` URL with a host and no embedded credentials.
- `contact` (optional): max 256 characters, no NUL bytes; persisted on disk for triage and omitted from public HTTP responses.

Response (`201 Created`, `Location: /v1/open/bug-reports/{id}`):

```json
{
  "id": "bug-0123456789abcdef01234567",
  "status": "received",
  "title": "Missed null dereference in parser",
  "description": "Empty input causes nil dereference in parseHeader.",
  "category": "missed-bug",
  "review_id": "open-0123456789abcdef01234567",
  "repo": "owner/repo",
  "url": "https://github.com/owner/repo/pull/42",
  "created_at": "2026-12-17T08:00:00Z",
  "rate_limit": {
    "limit": 30,
    "remaining": 29,
    "reset_at": "2026-12-17T09:00:00Z"
  }
}
```

Reports are persisted atomically as one JSON file per ID (`<id>.json`, mode
`0600`) in `VERIFORGE_BUG_REPORTS_DIR` (default `/var/lib/veriforge/bug-reports`),
bounded at 10,000 files and `VERIFORGE_BUG_REPORTS_MAX_BYTES` (default 64 MiB),
evicting the oldest files first when a cap is exceeded. Storage failures return
`503 bug_report_unavailable` and refund the rate-limit charge.

### `GET /v1/open/bug-reports/{id}`

Returns the persisted report (`200 OK`, omitting `contact`) without consuming
rate-limit budget, or structured `404 bug_report_not_found` for unknown or
invalid IDs.

## Review job contract

`contracts/review-job.schema.json` defines the submission body. Required
fields are `job_id`, `repository`, `commit_sha` (min length 7), and `mode`
(`review`, `security`, or `qa`); optional fields are `pull_request` (integer
≥ 1), `files` (string array), and `contents` (at most 50 `{path, content}`
excerpts; path ≤ 512 chars, content ≤ 2,000,000 chars each and ≤ 2,000,000
chars in total; inputs above the single-call budget of 200,000 chars per file
and 400,000 in total are split automatically, and the split must fit at most
20 chunks of 400,000 chars — both limits are checked independently and the
submission is rejected when either is exceeded).
Excerpt paths must be unique — the schema permits duplicates but the
platform rejects them with `400 invalid_review_job`. Unknown fields are
rejected.

`POST /v1/reviews` validates the job, checks the caller's tenant and repository
binding, and returns `202 Accepted` with a `queued` result. An `Idempotency-Key`
replay returns the existing job (`200`); reusing a key with a different
payload returns `409 Conflict`.

Completed results follow `contracts/review-result.schema.json`: each finding
carries `severity`, `title`, and `validated`, plus optional `file`, `line`, and
`evidence`. The response usually reports `model_status` (`reviewed`,
`skipped`, or `failed`) so a fallback result is never confused with a model
review, but the field is optional and can be absent; treat an absent status
as unknown rather than assuming either.

When production bug-bank retrieval (`VERIFORGE_BUGBANK_ENABLED=true`; opt-in
`false` binary default, enabled by default in `docker-compose.staging.yml` and
overridable to `false`) injects one or more compressed entries before the model
call, completed responses (`GET /v1/reviews/{job_id}`, `/v1/open/reviews`, and
durable open recordings) include an optional `bug_bank` object for
bank-assisted tracing:

```json
{"assisted":true,"entries":[{"id":"pb-example","class":"path-traversal","language":"Go","similarity":0.5421}]}
```

When retrieval is disabled (the binary/local default) or no production entry
clears the similarity floor, `bug_bank` is omitted and nothing is injected into
the prompt.
The internal `bug_bank_hints` field on `contracts/review-job.schema.json` is
attached only by the platform worker before calling the AI service; external
clients submitting `bug_bank_hints` to `POST /v1/reviews` are rejected with
`400 Bad Request`. Stored entry provenance is never forwarded in hints or
returned in `bug_bank`.

## Example: submit and poll

Start the [local services](../README.md#local-development-four-terminals) first (AI on 8090,
platform on 8080, gateway on 8091). Export the same generated token you
configured for the platform and gateway, then submit the valid contract
fixture in `tests/fixtures/review-job/valid/basic.json`. Note: the bearer
token passed with `-H` is visible in the local process list while `curl`
runs; on a shared machine, pass it through a private `curl --config` file
instead (see the pattern in
[`services/security-rust/README.md`](../services/security-rust/README.md)).

```bash
export VERIFORGE_LOCAL_TOKEN='replace-with-a-generated-local-secret'

curl -s -X POST http://127.0.0.1:8080/v1/reviews \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $VERIFORGE_LOCAL_TOKEN" \
  -H 'X-Veriforge-Tenant: local-tenant' \
  -H 'Idempotency-Key: api-example-1' \
  -d '{"job_id":"job-002","repository":"sieralabs/veriforge","commit_sha":"abcdef1","mode":"review"}'
```

Response (`202 Accepted`):

```json
{"job_id":"job-002","status":"queued","findings":[]}
```

Poll until the job reaches a terminal state (`completed`, `failed`, or
`cancelled`); a single poll can return `queued` before the worker's next
tick. The platform worker forwards the job to the AI service, which
completes it with the deterministic fallback when no model API key is
configured and the job carries no excerpts:

```bash
terminal=
failed=
for i in $(seq 1 30); do
  result=$(curl -s --fail --max-time 10 http://127.0.0.1:8080/v1/reviews/job-002 \
    -H "Authorization: Bearer $VERIFORGE_LOCAL_TOKEN" \
    -H 'X-Veriforge-Tenant: local-tenant') || { echo "poll request failed"; failed=1; break; }
  echo "$result"
  case "$result" in
    *'"status":"completed"'*|*'"status":"failed"'*|*'"status":"cancelled"'*) terminal=1; break ;;
  esac
  sleep 2
done
[ -n "$terminal" ] || [ -n "$failed" ] || echo "job-002 did not reach a terminal state; keep polling"
```

```json
{"job_id":"job-002","status":"completed","findings":[],"model_status":"skipped"}
```

`model_status` distinguishes the fallback from a real model review: `reviewed`
when the model adapter ran, `skipped` when it was inert or the job had no
contents, `failed` when a configured adapter failed and the fallback result
was returned. This completed result is the worker fixture in
`services/platform-go/worker_test.go` (`workerTestFindingsJSON`), shown
verbatim:

```json
{"job_id":"job-1","status":"completed","model_status":"reviewed","findings":[{"severity":"high","file":"main.go","line":12,"title":"SQL injection risk","evidence":"user input concatenated into query","validated":true},{"severity":"medium","file":"util.go","line":3,"title":"Missing error check","evidence":"error ignored","validated":false}]}
```

## Command validation

`POST /v1/validate` accepts exactly one command string and checks it against
an exact-match allowlist of nine strings (from
`services/security-rust/src/main.rs`):

```text
cargo check --locked
cargo clippy --locked --all-targets --all-features -- -D warnings
cargo fmt -- --check
cargo test --locked
git diff --check
git status --short
go test ./...
go vet ./...
python -m py_compile services/ai-python/server.py
```

The gateway validates intent only — it never executes commands or invokes a
shell.

```bash
curl -s -X POST http://127.0.0.1:8091/v1/validate \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $VERIFORGE_LOCAL_TOKEN" \
  -d '{"command":"git diff --check"}'
# {"allowed":true,"reason":"command passed security policy"}

curl -s -X POST http://127.0.0.1:8091/v1/validate \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $VERIFORGE_LOCAL_TOKEN" \
  -d '{"command":"curl https://example.com"}'
# {"allowed":false,"reason":"command is not permitted by the security policy"}
```

Both responses are HTTP 200; `allowed` carries the decision.

## Source scan

To scan source text, POST `{"source": "<code text>"}` to `/v1/scan`. Scanning
a Python snippet where an unsanitized `--output` argument reaches
`open(args.output, "w")` returns one finding:

```json
{"findings":[{"severity":"high","line":7,"message":"path traversal: unsanitized command-line argument 'output' reaches a file write at line 7 without validation, canonicalization, or an allowlist check"}]}
```

The scan runs 21 deterministic, statement-oriented pattern rules: path
traversal plus 20 precision-first rules across injection (`sql-injection`,
`command-injection`, `code-injection`), auth (`hardcoded-secret`,
`tls-verification-disabled`, `jwt-verification-disabled`), access control
(`permissive-cors-credentials`, `allow-any-authorization`, `open-redirect`),
XSS (`xss-raw-html-sink`, `xss-autoescape-disabled`), deserialization
(`unsafe-deserialization`, `xxe-entity-resolution`), SSRF
(`ssrf-request-url`), crypto misuse (`weak-hash-security-context`,
`weak-random-security-context`, `insecure-cipher`), and denial of service
(`catastrophic-regex`, `unbounded-request-body`,
`unsafe-archive-extraction`). Each non-path-traversal message is prefixed
with its rule id. Safe forms such as parameterized queries, argument-array
process execution, sanitized HTML, safe YAML loading, and explicit origin
allowlists are deliberately not reported. The scan is a heuristic pattern
check, not a dataflow analysis or a SAST tool: it can miss flows it does not
model (for example a dangerous value built in one statement and used in
another) and can over-report intentional configurations. An empty result is
not proof that source is safe. Scan findings are capped at 200 per scan,
with an explicit incomplete-scan finding when the cap is reached.

## Open coding workspace and isolated sandbox

The `/workspace` coding panel uses three unauthenticated same-origin endpoints
on the Go platform. They share the open-review per-IP sliding-window rate
limiter, `RateLimit-*` headers, trusted-proxy handling, and
`VERIFORGE_RATE_LIMIT_ALLOWLIST` bypass rules (untrusted forwarded headers are
never allowlisted). Project state is held in browser memory; the platform keeps
at most 64 in-memory coding turn results for 15 minutes after completion.

### `POST /v1/open/coding/turns`

Validates and charges one per-IP rate-limit unit, queues a coding turn
asynchronously (to avoid public edge timeouts), and returns `202 Accepted` with
`Location: /v1/open/coding/turns/{job_id}`:

```json
{
  "message": "Add a greet helper and call it from main.py",
  "files": [{"path": "main.py", "content": "print('hello')\n"}],
  "history": [{"role": "user", "content": "Start a small Python script"}]
}
```

Response (`202 Accepted`):

```json
{"job_id":"code-0123456789abcdef0123456789abcdef","status":"queued","rate_limit":{"limit":30,"remaining":29,"reset_at":"2026-12-16T08:00:00Z"}}
```

Limits and validation (enforced in Go before any model call; unknown fields and
trailing JSON are rejected):

- Request body cap: 2 MiB (`413 request_too_large`).
- `message`: 1–8,000 characters, non-blank, no NUL bytes.
- `history`: up to 20 items, `role` in `{"user", "assistant"}`, each 1–8,000
  characters, aggregate ≤ 40,000 characters, no NUL bytes.
- `files`: up to 50 files, unique paths, each content ≤ 100,000 characters,
  aggregate ≤ 400,000 characters, no NUL bytes.
- Path rules: relative forward-slash paths of length ≤ 512 using only
  `[A-Za-z0-9._/-]`; no empty, `.`, or `..` segments; no leading `./` or
  trailing `/`. Secret-looking basenames are rejected (`.env`, `.env.*` except
  `.env.example`, `*.pem`, `*.key`, `*.p12`, `id_rsa*`, `id_ed25519*`,
  `credentials*`, and `*secret*`).
- Discovery: deterministic scoring ranks path matches highest, then symbol
  definitions and capped content mentions, with an entrypoint bonus and a test
  file penalty unless the message mentions tests/specs, selecting up to 12
  files and 120,000 characters of context for the AI service (`POST /v1/code`).
- Concurrency and timeouts: 2 concurrent model turns (additional accepted turns
  queue in memory); AI HTTP and outer job timeouts are derived from
  `VERIFORGE_AI_MODEL_TIMEOUT_SECONDS`, `VERIFORGE_AI_FALLBACK_MODEL_NAME`, and
  `VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS` (default 630 s AI HTTP / 660 s
  job timeout covering primary 300 s + fallback 300 s + headroom, capped at
  20 minutes), 1 MiB AI response cap, redirects disallowed.
- Defense-in-depth output validation: `reply` ≤ 8,000 chars, `plan` 1–8 steps
  ≤ 500 chars each, `files` ≤ 8 valid non-secret unique paths (each ≤ 60,000
  chars, total ≤ 200,000 chars, no `[REDACTED]` markers), `action` (`create` or
  `update`) computed server-side, and `run` either `null` or a valid
  `{language, entrypoint}` present after writes with a matching extension
  (`.py` for `python`, `.js`/`.mjs` for `node`). Any violation fails the job
  with `invalid_model_output` and returns no partial writes.

### `GET /v1/open/coding/turns/{job_id}`

Polls a coding turn without consuming rate-limit budget. Returns `404` for
unknown or expired IDs. Terminal `completed` responses include `reply`, `plan`,
`discovered_files` (`path`, `score`, `reason`), `files` (`path`, `content`,
`action`), `run` (object or `null`), `model`, `model_status` (`"completed"`),
and `rate_limit`. Terminal `failed` responses return `error` (`code`, `message`)
— for example `model_unavailable` when no model is configured, `model_timeout`,
or `invalid_model_output` — with no fabricated fields.

### `POST /v1/open/coding/run`

Synchronously executes validated project files in a fresh per-run E2B cloud
sandbox via the Unix-socket E2B sandbox broker (`VERIFORGE_CODING_SANDBOX_SOCKET`):

```json
{
  "language": "python",
  "entrypoint": "main.py",
  "files": [{"path": "main.py", "content": "print('hello')\n"}]
}
```

Response (`200 OK`):

```json
{"exit_code":0,"stdout":"hello\n","stderr":"","duration_ms":650,"timed_out":false,"truncated":false,"rate_limit":{"limit":30,"remaining":28,"reset_at":"2026-12-16T08:00:00Z"}}
```

- Charges one rate-limit unit per run. Concurrency is capped at 2 active runs;
  saturation (`sandbox_busy`), pre-dispatch broker dial failure, or an
  unconfigured/unavailable E2B broker (including when `E2B_API_KEY` is unset,
  returning `sandbox_unavailable` or `sandbox_runtime_unavailable`) returns
  `503` and refunds the rate-limit charge. Client cancellation (`408
  sandbox_cancelled`), request timeout (`504 sandbox_timeout`), and
  post-dispatch E2B transport or API errors (`502 sandbox_error`) do **not**
  refund the rate-limit charge because the broker may already have started
  execution.
- No user-supplied command, arguments, or environment variables exist in the
  API. Only validated `language` (`python` | `node`), `entrypoint` (must exist
  in `files` and match `.py` or `.js`/`.mjs`), and `files` are forwarded.

### Sandbox isolation boundaries

`services/sandbox-runner` runs as a separate hardened Unix-socket E2B broker
container in `docker-compose.staging.yml`. No user code executes locally or is
written to the host/container filesystem:

- **E2B cloud sandbox execution:** Every run creates a fresh E2B sandbox with
  `allow_internet_access=False`, bounded lifecycle timeout
  (`VERIFORGE_E2B_LIFECYCLE_SECONDS`, default 90 s, clamped 30–300 s), optional
  template (`VERIFORGE_E2B_TEMPLATE`, default E2B base template providing
  Python 3.11 and Node 20 standard libraries), and metadata
  `{"app": "veriforge-coding"}`. Sandboxes are never reused across runs and are
  always destroyed (`kill()`) in a `finally` block after the run.
- **Broker isolation & credentials:** The broker holds `E2B_API_KEY`
  server-side (never exposed to clients or `/healthz`, which reports only
  `e2b_configured: true|false`). The platform reaches the broker solely over a
  shared tmpfs Unix domain socket volume (`/run/veriforge-sandbox/runner.sock`);
  the broker container has no TCP listener, joins `egress_net` only to reach the
  E2B API, and keeps `read_only: true`, ephemeral `/tmp` tmpfs (`64m`),
  `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, non-root UID
  `10002`, `mem_limit: 512m`, `cpus: 1.0`, and `pids_limit: 128`.
- **Fixed command & output bounds:** Validated files are uploaded into
  `/home/user/project/<path>` inside E2B and executed with one fixed command
  (`python3 ./<entrypoint>` or `node ./<entrypoint>`, shell-quoted) in
  `cwd=/home/user/project` with minimal envs (`PYTHONDONTWRITEBYTECODE=1`,
  `PYTHONNOUSERSITE=1`, `NODE_NO_WARNINGS=1`) and a 10 s command timeout.
  The broker calls `e2b==2.64.0` `commands.run(..., on_stdout=..., on_stderr=..., retain_output=False)`
  so the SDK does not accumulate full `stdout`/`stderr` buffers in memory; the
  broker's streaming callbacks retain at most 64 KiB of UTF-8 bytes per stream
  (never splitting multi-byte code points) and discard all further chunks on a
  truncated stream (`truncated: true`). Because the SDK has no client-side total
  stream or per-frame byte cap (an individual decoded RPC chunk is still
  transiently materialized before the callback runs, and a process could
  otherwise flood bytes until timeout), the broker also enforces a hard 1 MiB
  combined streamed-output ceiling across `stdout` and `stderr`: exceeding it
  aborts the stream immediately, destroys the sandbox (`kill()`), and returns
  `exit_code: null`, `timed_out: false`, `truncated: true` with the up-to-64 KiB
  prefixes captured before abort. Timeouts report `timed_out: true, exit_code: null`
  along with any streamed output captured up to the 64 KiB cap before deadline.
