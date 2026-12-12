<p align="center">
  <img src="docs/banner.png" alt="Veriforge — verify, fix, ship" width="100%">
</p>

<h1 align="center">Veriforge</h1>

<p align="center">
  Evidence-based code review, secure validation, and automated remediation.
  <br>
  Every finding is tied to a commit, carries evidence, and is reproducible.
</p>

<p align="center">
  <a href="https://github.com/sieralabs/veriforge/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/sieralabs/veriforge/ci.yml?branch=main&label=CI" alt="CI"></a>
  <img src="https://img.shields.io/badge/Go-1.27.4-00ADD8?logo=go&logoColor=white" alt="Go 1.27.4">
  <img src="https://img.shields.io/badge/Rust-2021%20edition-DEA584?logo=rust&logoColor=black" alt="Rust 2021 edition">
  <img src="https://img.shields.io/badge/Python-3.12-3776AB?logo=python&logoColor=white" alt="Python 3.12">
  <img src="https://img.shields.io/badge/TypeScript-dashboard-3178C6?logo=typescript&logoColor=white" alt="TypeScript dashboard">
  <img src="https://img.shields.io/badge/Docker-Compose%20staging-2496ED?logo=docker&logoColor=white" alt="Docker Compose staging">
  <img src="https://img.shields.io/badge/Contracts-JSON%20Schema%202020--12-5B5BD6" alt="Contracts: JSON Schema 2020-12">
  <img src="https://img.shields.io/badge/License-not%20specified-lightgrey" alt="License: not specified">
</p>

Veriforge turns a pull request or commit into a structured review result: the
Go platform queues and authorizes the job, the Python AI service analyzes the
submitted excerpts, and the Rust security gateway validates commands and scans
source text — all behind versioned JSON contracts.

## Contents

- [What it does](#what-it-does)
- [Architecture](#architecture)
- [Quick start (Docker staging)](#quick-start-docker-staging)
- [Local development](#local-development)
- [Configuration](#configuration)
- [API usage](#api-usage)
- [Example: a review from submit to completion](#example-a-review-from-submit-to-completion)
- [Dashboard and demo](#dashboard-and-demo)
- [Checks](#checks)
- [Project layout](#project-layout)
- [Limitations](#limitations)
- [Documentation](#documentation)
- [License](#license)

## What it does

- **Queues review jobs with ownership.** `POST /v1/reviews` validates a job
  against `contracts/review-job.schema.json`, checks the caller's tenant and
  repository binding, and returns `202 Accepted` with a `queued` result.
  Idempotency-Key replays return the existing job; a reused key with a
  different payload returns `409 Conflict`.
- **Runs analysis in the Python service.** A Go worker forwards each job to
  `POST /v1/analyze`. With no model API key configured — or no excerpts to
  review — the service returns the deterministic fallback: `completed` with
  empty findings and `model_status: "skipped"`.
- **Publishes contract-shaped findings.** Completed results follow
  `contracts/review-result.schema.json`: each finding carries `severity`,
  `title`, and `validated`, plus optional `file`, `line`, and `evidence`.
  The response also reports `model_status` (`reviewed`, `skipped`, or
  `failed`) so a fallback result is never confused with a model review.
- **Validates commands against an allowlist.** The Rust gateway accepts only
  nine exact command strings (listed under [API usage](#api-usage)); every
  other command is denied. It validates intent only — it never executes
  commands or invokes a shell.
- **Scans source for path traversal.** `POST /v1/scan` reports deterministic
  findings when an unsanitized path source (CLI argument, environment
  variable, request parameter, or path-named parameter) reaches a file
  open/write/create without an intervening validation step.
- **Accepts GitHub webhooks.** Native webhooks verify the HMAC signature,
  bind to a configured tenant/repository identity, and use the event plus a
  SHA-256 body digest for replay semantics. See
  [docs/github-webhooks.md](docs/github-webhooks.md).
- **Shows jobs in the dashboard.** The TypeScript dashboard lists review jobs
  with findings, logs, reproduction steps, and provenance. It runs on a demo
  adapter by default; see [Dashboard and demo](#dashboard-and-demo).

## Architecture

| Service | Path | Port | Responsibility |
| --- | --- | --- | --- |
| Platform (Go) | `services/platform-go` | 8080 | Review API, job lifecycle, authorization, worker that calls the AI service |
| AI service (Python) | `services/ai-python` | 8090 | `POST /v1/analyze` pipeline, model adapter, redaction, deterministic fallback |
| Security gateway (Rust) | `services/security-rust` | 8091 | Command allowlist validation, path-traversal scan, token admin endpoints |
| Dashboard (TypeScript) | `apps/dashboard` | 5173 dev | Operator UI for job lifecycle, findings, and provenance |
| Contracts | `contracts` | — | JSON Schemas shared by every service |

```text
                    ┌─────────────────────────────┐
GitHub webhook ───▶ │ Go platform :8080            │
Client ───────────▶ │  queue · authorize · worker  │
                    └──────┬───────────────┬───────┘
                           │ review job    │ findings
                           ▼               ▼
                    Python AI :8090   review-result
                    analyze · redact  (final result)
                           ▲
Rust gateway :8091 ────────┘ validate / scan (Bearer auth)
Dashboard :5173 ───────────  demo or live adapter (see below)
```

Design rules enforced in code:

1. Services communicate through the versioned contracts in `contracts/`, not
   shared implementation details.
2. Only the Go platform creates review jobs and publishes final findings.
3. Repository code and submitted excerpts are untrusted input: findings are
   validated against the finding schema, and secret-shaped values are
   redacted before publication. Redaction keys on sensitive field names and
   credential-assignment patterns (for example `token = "..."` or an
   `Authorization` value); a plain string literal such as
   `const x = "s3cr3tvalue"` is not masked and would reach the model
   provider unchanged. Never submit excerpts that contain secrets.
4. Every service exposes `/healthz` and returns structured JSON errors.
5. Resources are bounded: request-size caps, content limits (at most 20
   files, 50,000 characters each, 100,000 in total), timeouts, and a
   tenant quota (100 submissions by default).

## Quick start (Docker staging)

The staging bundle in `docker-compose.staging.yml` builds all four services.
Only the dashboard is published, on loopback (`127.0.0.1:8088` by default);
platform, AI, and security stay on internal Compose networks.

Provision secrets in a root-owned, mode-`0600` file outside the repository,
as required by [docs/ops-staging-hardening.md](docs/ops-staging-hardening.md).
Do not put staging tokens in a repository `.env` (a plain `cp` creates it
mode `0644` under a typical umask):

```bash
sudo install -d -m 0750 -o root -g root /etc/veriforge
# Create the env file only when missing; installing over it would erase
# credentials an operator already provisioned. Either way, enforce the
# required owner and mode before editing.
sudo test -e /etc/veriforge/staging.env || sudo install -m 0600 -o root -g root /dev/null /etc/veriforge/staging.env
sudo chown root:root /etc/veriforge/staging.env
sudo chmod 0600 /etc/veriforge/staging.env
sudoedit /etc/veriforge/staging.env
# Set the two required values (they have no defaults). See .env.example for
# every key; use generated secrets and never commit or print this file:
#   VERIFORGE_SECURITY_TOKEN
#   VERIFORGE_PLATFORM_AUTH_IDENTITIES

# Run Compose with sudo: the env file is root-owned and mode 0600, and the
# Compose CLI reads --env-file itself before talking to the daemon.
# Safe topology check (does not render secret values):
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml config --no-interpolate

sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml up -d --build
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml ps

dashboard_endpoint=$(sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml port dashboard 8080)
curl --fail "http://${dashboard_endpoint}/healthz"
# {"service":"dashboard","status":"ok"}

sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml down
```

`VERIFORGE_PLATFORM_AUTH_IDENTITIES` is a JSON array; each identity binds a
token to one principal, tenant, and repository:

```json
[{"token":"replace-with-a-generated-secret","id":"staging-user","tenant_id":"staging-tenant","repository":"org/repo","role":"owner"}]
```

Valid roles are `owner`, `operator`, `reviewer`, and `service`.
`VERIFORGE_SECURITY_ADMIN_TOKEN` is optional: leave it empty to disable the
gateway admin endpoints. Put TLS and any reverse proxy in front of the
dashboard before exposing staging beyond the local host.

## Local development

Prerequisites: Go 1.27.4 (`services/platform-go/go.mod`), a Rust toolchain
(edition 2021; Docker uses `rust:1-bookworm`), Python 3.12 (Docker and CI;
`pyproject.toml` requires ≥ 3.11), and Node 22 (`apps/dashboard/Dockerfile`).

Python AI service — terminal 1 (no third-party dependencies):

```bash
cd services/ai-python
VERIFORGE_AI_HOST=127.0.0.1 python3 server.py
# listening on port 8090
```

Go platform — terminal 2. The platform refuses to start without explicit
identity configuration (auth mode defaults to `enforced`). Generate a local
secret first (for example `openssl rand -hex 16`) and use it in both
terminals below and in the API example; never reuse a placeholder or example
value outside a throwaway local run:

```bash
cd services/platform-go
export VERIFORGE_LOCAL_TOKEN='replace-with-a-generated-local-secret'
export VERIFORGE_PLATFORM_AUTH_IDENTITIES="[{\"token\":\"$VERIFORGE_LOCAL_TOKEN\",\"id\":\"local-user\",\"tenant_id\":\"local-tenant\",\"repository\":\"sieralabs/veriforge\",\"role\":\"owner\"}]"
export VERIFORGE_AI_ANALYZE_URL='http://127.0.0.1:8090/v1/analyze'
go run .
# veriforge platform listening on :8080
```

The platform has no host/bind setting: it listens on all interfaces
(`Addr: ":8080"` in `services/platform-go/main.go`). Run this example only
on a trusted network, or block port 8080 from remote access (host firewall
or network namespace); loopback-only binding would require a code change.

Rust security gateway — terminal 3 (use your own generated value, not the
placeholder):

```bash
cd services/security-rust
VERIFORGE_SECURITY_TOKEN='replace-with-a-generated-local-secret' cargo run
# veriforge security gateway listening on 127.0.0.1:8091
```

For the hardened token-file quickstart (mode-`0600` token under
`$XDG_STATE_HOME/veriforge/`), see
[`services/security-rust/README.md`](services/security-rust/README.md).

Dashboard — terminal 4:

```bash
cd apps/dashboard
npm install
npm run dev
# Vite dev server on http://127.0.0.1:5173 (demo data by default)
```

## Configuration

### Platform (`services/platform-go`)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_PLATFORM_AUTH_IDENTITIES` | Yes | — | JSON array of `{token, id, tenant_id, repository, role}` identities |
| `VERIFORGE_PLATFORM_AUTH_MODE` | No | `enforced` | `enforced` or `dogfood`; other values are rejected |
| `VERIFORGE_PLATFORM_PORT` | No | `8080` | Listen port (1–65535) |
| `VERIFORGE_PLATFORM_QUOTA_PER_TENANT` | No | `100` | Submissions per tenant |
| `VERIFORGE_PLATFORM_STATE_PATH` | No | unset | Private JSON snapshot path for durable lifecycle state |
| `VERIFORGE_PLATFORM_MAX_JOBS` | No | `1000` | Retained records when durable state is enabled |
| `VERIFORGE_PLATFORM_RETENTION` | No | `0` (disabled) | Retention for completed/cancelled records, e.g. `24h` |
| `VERIFORGE_AI_ANALYZE_URL` | No | `http://ai:8090/v1/analyze` | AI analyze endpoint used by the worker |
| `VERIFORGE_AI_ANALYZE_TIMEOUT` | No | derived (690s at defaults) | End-to-end analyze deadline, e.g. `90s` |
| `VERIFORGE_GITHUB_WEBHOOK_SECRET` | Webhook only | — | HMAC secret for `POST /v1/webhooks/github` |
| `VERIFORGE_GITHUB_ALLOWED_REPOSITORIES` | Webhook only | — | Comma-separated `org/repo` allowlist |
| `VERIFORGE_GITHUB_WEBHOOK_TENANT` | Webhook only | — | Tenant that owns webhook-accepted jobs |
| `VERIFORGE_GITHUB_WEBHOOK_MAX_SKEW` | No | `5m` | Trusted-relay timestamp window |
| `VERIFORGE_GITHUB_TRUSTED_RELAY_FRESHNESS` | No | `false` | Require a fresh signed relay timestamp |

Without `VERIFORGE_PLATFORM_STATE_PATH`, lifecycle state is process-local:
jobs are retained for 30 minutes after their last update, capped at 10,000
entries. With a state path, writes use a `0600` temporary file with atomic
replacement, running jobs are re-queued on restart, and generation tokens
reject stale workers.

### AI service (`services/ai-python`)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_AI_HOST` | No | all interfaces | Bind address; set `127.0.0.1` for local runs |
| `VERIFORGE_AI_PORT` | No | `8090` | Listen port (1–65535) |
| `VERIFORGE_LOG_LEVEL` | No | `INFO` | Python logging level |
| `VERIFORGE_AI_MODEL_API_KEY` | For model reviews | empty | Empty means inert: deterministic fallback, `model_status: "skipped"` |
| `VERIFORGE_AI_MODEL_BASE_URL` | No | `https://api.meta.ai/v1` | Model provider base URL |
| `VERIFORGE_AI_MODEL_NAME` | No | `muse-ember-1.1` | Model name sent to the provider |
| `VERIFORGE_AI_MODEL_TIMEOUT_SECONDS` | No | `300` | Provider socket timeout (clamped to the 3570s provider cap) |

### Security gateway (`services/security-rust`)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_SECURITY_TOKEN` | Yes | — | Bearer token for `/v1/validate` and `/v1/scan` |
| `VERIFORGE_SECURITY_ADMIN_TOKEN` | No | empty = disabled | Bearer token for `/v1/admin/token/*` |
| `VERIFORGE_SECURITY_HOST` | No | `127.0.0.1` | Bind address (Compose sets `0.0.0.0` inside the network) |
| `VERIFORGE_SECURITY_PORT` | No | `8091` | Listen port (1–65535) |

Tokens must be non-empty visible ASCII without whitespace, at most 512
bytes. The gateway fails closed at startup when the token is missing or
invalid, compares tokens in constant time, and never logs or returns them.

### Dashboard and Compose

| Variable | Where | Purpose |
| --- | --- | --- |
| `VITE_VERIFORGE_DASHBOARD_ADAPTER` | Dashboard build/dev | `live` selects the HTTP adapter; unset uses demo data |
| `VITE_VERIFORGE_API_BASE_URL` | Dashboard build/dev | Base URL for the live adapter |
| `VITE_VERIFORGE_REVIEWS_PATH`, `VITE_VERIFORGE_CANCEL_PATH`, `VITE_VERIFORGE_RETRY_PATH`, `VITE_VERIFORGE_LOGS_PATH`, `VITE_VERIFORGE_REPRODUCTION_PATH`, `VITE_VERIFORGE_PROVENANCE_PATH` | Dashboard build/dev | Adapter paths; `:jobId` is substituted per job |
| `DASHBOARD_PORT` | Compose | Host loopback port for the dashboard (default `8088`) |
| `COMPOSE_PROJECT_NAME` | Compose | Compose project name (default `veriforge-staging`) |
| `VERIFORGE_EVAL_DATASET_DIR` | Compose | Host directory for the eval bug-bank dataset |
| `VCS_REF` | Compose builds | Image revision label (`org.opencontainers.image.revision`) |

See [`.env.example`](.env.example) for the staging defaults. Vite `VITE_*`
variables are baked in at build time; the staging Compose service does not
set them, so the staging dashboard serves demo data (see
[Limitations](#limitations)).

## API usage

Platform requests require `Authorization: Bearer <token>` and
`X-Veriforge-Tenant: <tenant_id>`; the token's identity must be bound to the
job's `repository`. Security gateway requests require
`Authorization: Bearer <token>` (admin endpoints use the separate admin
token). The AI service has no built-in auth — keep it on loopback or an
internal network, as the Compose file does.

| Service | Method and path | Auth | Purpose |
| --- | --- | --- | --- |
| Platform | `GET /healthz`, `GET /readyz`, `GET /metrics` | No | Liveness, readiness (`ready`), JSON metrics snapshot |
| Platform | `POST /v1/reviews` | Bearer + tenant | Submit a review job; `202` queued, `200` on idempotent replay |
| Platform | `GET /v1/reviews/{job_id}` | Bearer + tenant | Current `review-result`, or structured `404` |
| Platform | `POST /v1/reviews/{job_id}/cancel` | Bearer + tenant | Cancel a job |
| Platform | `POST /v1/webhooks/github` | HMAC signature | GitHub webhook intake (see docs) |
| AI | `GET /healthz` | No | Liveness |
| AI | `POST /v1/analyze` | No (internal only) | Analyze a review job; returns the `review-result` shape |
| Security | `GET /healthz` | No | Liveness |
| Security | `POST /v1/validate` | Bearer | Check one exact command string against the allowlist |
| Security | `POST /v1/scan` | Bearer | Scan source text for path-traversal findings |
| Security | `POST /v1/admin/token/rotate`, `/revoke`, `/reload` | Admin Bearer | Token administration (no token material returned) |
| Dashboard (nginx) | `GET /healthz` | No | Static-host liveness in the Compose image |

Review job fields (`contracts/review-job.schema.json`): required `job_id`,
`repository`, `commit_sha` (min length 7), and `mode` (`review`, `security`,
or `qa`); optional `pull_request` (integer ≥ 1), `files` (string array), and
`contents` (at most 20 `{path, content}` excerpts; path ≤ 512 chars, content
≤ 50,000 chars each, ≤ 100,000 chars in total). Unknown fields are rejected.

The `POST /v1/validate` allowlist (exact strings, from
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

## Example: a review from submit to completion

Start the [local services](#local-development) first (AI on 8090, platform
on 8080, gateway on 8091). Export the same generated token you configured
for the platform and gateway, then submit the valid contract fixture in
`tests/fixtures/review-job/valid/basic.json`. Note: the bearer token passed
with `-H` is visible in the local process list while `curl` runs; on a
shared machine, pass it through a private `curl --config` file instead (see
the pattern in [`services/security-rust/README.md`](services/security-rust/README.md)):

```bash
export VERIFORGE_LOCAL_TOKEN='replace-with-a-generated-local-secret'

curl -s -X POST http://127.0.0.1:8080/v1/reviews \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $VERIFORGE_LOCAL_TOKEN" \
  -H 'X-Veriforge-Tenant: local-tenant' \
  -H 'Idempotency-Key: readme-example-1' \
  -d '{"job_id":"job-001","repository":"sieralabs/veriforge","commit_sha":"abcdef1","mode":"review"}'
```

Response (`202 Accepted`):

```json
{"job_id":"job-001","status":"queued","findings":[]}
```

Poll the job status. The platform worker forwards the job to the AI service,
which completes it with the deterministic fallback because no model API key
is configured and the job carries no excerpts:

```bash
curl -s http://127.0.0.1:8080/v1/reviews/job-001 \
  -H "Authorization: Bearer $VERIFORGE_LOCAL_TOKEN" \
  -H 'X-Veriforge-Tenant: local-tenant'
```

```json
{"job_id":"job-001","status":"completed","findings":[],"model_status":"skipped"}
```

`model_status` distinguishes the fallback from a real model review:
`reviewed` when the model adapter ran, `skipped` when it was inert or the
job had no contents, `failed` when a configured adapter failed and the
fallback result was returned. When a model is configured and returns
findings, each finding uses exactly the fields from
`contracts/review-result.schema.json`. This completed result is the worker
fixture in `services/platform-go/worker_test.go` (`workerTestFindingsJSON`),
shown verbatim:

```json
{"job_id":"job-1","status":"completed","model_status":"reviewed","findings":[{"severity":"high","file":"main.go","line":12,"title":"SQL injection risk","evidence":"user input concatenated into query","validated":true},{"severity":"medium","file":"util.go","line":3,"title":"Missing error check","evidence":"error ignored","validated":false}]}
```

Security gateway validation (allowed and denied commands):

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

Both responses are HTTP 200; `allowed` carries the decision. To scan source
text, POST `{"source": "<code text>"}` to `/v1/scan`. For example, scanning a
Python snippet where an unsanitized `--output` argument reaches
`open(args.output, "w")` returns one finding:

```json
{"findings":[{"severity":"high","line":7,"message":"path traversal: unsanitized command-line argument 'output' reaches a file write at line 7 without validation, canonicalization, or an allowlist check"}]}
```

## Dashboard and demo

`npm run dev` in `apps/dashboard` starts the Vite dev server on port 5173.
By default the dashboard uses its built-in demo adapter
(`demoJobs` in `apps/dashboard/src/adapter.ts`), which returns one completed
job — `rvw_8f31d2` for `sieralabs/veriforge` pull request 14 — so you can
explore the queue, finding detail, logs, reproduction, and provenance views
without any backend.

Set `VITE_VERIFORGE_DASHBOARD_ADAPTER=live` with
`VITE_VERIFORGE_API_BASE_URL` and the `VITE_VERIFORGE_*_PATH` variables to
point the dashboard at an HTTP backend that serves the
`dashboard-adapter/v1` contract defined in `apps/dashboard/src/adapter.ts`.
There is no public hosted demo; run the dashboard locally. In staging, the
dashboard image is a static nginx host with no API proxy, and Compose does
not set the `VITE_*` variables, so it serves the demo adapter.

## Checks

CI (`.github/workflows/ci.yml`) runs six jobs: Go, Python, Rust,
TypeScript dashboard, shared contracts, and integration. Equivalent local
commands (each service runs in a subshell so `cd` cannot leak into the next
command; run the block from the repository root):

```bash
# Go platform (CI fails the format gate when gofmt -l lists any file)
(cd services/platform-go && test -z "$(gofmt -l .)" && go vet ./... && go test ./...)

# Python AI service
(cd services/ai-python && python3 -m unittest discover -s tests)

# Rust security gateway
(cd services/security-rust && cargo fmt -- --check && cargo clippy --locked --all-targets --all-features -- -D warnings && cargo test --locked)

# TypeScript dashboard
(cd apps/dashboard && npm ci && npm run build && npm test)

# Shared contracts and integration (repository root; CI sets the timeout
# and installs the jsonschema validator the fixtures import. Use a venv:
# stock Ubuntu Python is externally managed and rejects system-wide pip
# installs. Debian/Ubuntu: if venv creation fails because ensurepip is
# missing, install the prerequisite first (sudo apt-get install python3-venv).
python3 -m venv .venv
.venv/bin/python -m pip install --disable-pip-version-check 'jsonschema>=4.23,<5'
.venv/bin/python -m json.tool contracts/review-job.schema.json >/dev/null && \
.venv/bin/python -m json.tool contracts/review-result.schema.json >/dev/null && \
.venv/bin/python -m json.tool contracts/eval-dataset-entry.schema.json >/dev/null && \
VERIFORGE_INTEGRATION_TIMEOUT=120 .venv/bin/python -m unittest tests.test_contracts tests.test_contract_fixtures tests.test_integration
```

## Project layout

```text
apps/dashboard/            TypeScript operator dashboard (Vite + nginx image)
contracts/                 Versioned JSON Schemas (review job/result, eval entry)
docs/                      Architecture, auth, webhooks, provenance, ops notes
services/platform-go/      Go platform API, lifecycle store, worker, eval CLI
services/ai-python/        Python analyze service, pipeline, model adapter
services/security-rust/    Rust security gateway (validate, scan, admin tokens)
services/sandbox-boundary/ Rust sandbox-boundary crate (workspace member)
tests/                     Contract fixtures and integration tests
docker-compose.staging.yml Staging stack (dashboard on 127.0.0.1:8088 only)
```

## Limitations

- **No license file.** This repository contains no `LICENSE` file yet; see
  [License](#license).
- **Model reviews are opt-in.** Without `VERIFORGE_AI_MODEL_API_KEY` (or
  without excerpts in the job), the AI service returns `completed` with
  empty findings via the deterministic fallback. Empty findings therefore
  do not prove a change is defect-free.
- **Dashboard live mode needs a `dashboard-adapter/v1` backend.** In this
  repository only the dashboard defines that contract; the Go platform
  returns the `review-result` contract instead. The staging dashboard image
  has no API proxy and Compose sets no `VITE_*` variables, so staging shows
  demo data.
- **Command validation is an exact-match allowlist** of nine strings. The
  gateway checks command intent only; it does not execute commands.
- **Source scanning is heuristic.** `/v1/scan` is a line-oriented pattern
  check, not a dataflow analysis: it can miss flows it does not model and
  can over-report. An empty scan result is not proof that a path is safe.
- **Defaults favor local safety over durability.** Lifecycle state is
  in-memory (30-minute retention, 10,000-entry cap) unless
  `VERIFORGE_PLATFORM_STATE_PATH` is set; gateway token revocation is
  process-local; the AI service listens unauthenticated, so deployments
  must keep it on loopback/internal networks behind their own TLS and auth.
  Staging has no TLS termination — add a reverse proxy before exposing it.

## Documentation

- [Architecture](docs/architecture.md) — service boundaries and data flow
- [Authorization and tenancy](docs/authz-tenancy.md)
- [Dashboard adapter](docs/dashboard-adapter.md)
- [GitHub webhooks](docs/github-webhooks.md)
- [Go platform persistence](docs/platform-go-persistence.md)
- [Provenance](docs/provenance.md)
- [Ops staging hardening](docs/ops-staging-hardening.md)
- [Security gateway README](services/security-rust/README.md)
- [Eval CLI README](services/platform-go/eval/README.md)

## License

No license file is present in this repository yet, so no license is granted
by this README. Add a `LICENSE` file (and update the badge above) before
redistributing the code.
