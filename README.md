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
  Use Veriforge <strong>before</strong> creating a PR: review vibe-coded
  changes pre-push and pre-PR, and secure them before they reach the PR.
</p>

<p align="center">
  <a href="https://github.com/veriforgeai/veriforge/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/veriforgeai/veriforge/ci.yml?branch=main&label=CI" alt="CI"></a>
  <img src="https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white" alt="Go 1.27.5">
  <img src="https://img.shields.io/badge/Rust-2021%20edition-DEA584?logo=rust&logoColor=black" alt="Rust 2021 edition">
  <img src="https://img.shields.io/badge/Python-3.12-3776AB?logo=python&logoColor=white" alt="Python 3.12">
  <img src="https://img.shields.io/badge/TypeScript-dashboard-3178C6?logo=typescript&logoColor=white" alt="TypeScript dashboard">
  <img src="https://img.shields.io/badge/Docker-Compose%20staging-2496ED?logo=docker&logoColor=white" alt="Docker Compose staging">
  <img src="https://img.shields.io/badge/Contracts-JSON%20Schema%202020--12-5B5BD6" alt="Contracts: JSON Schema 2020-12">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-BUSL--1.1-blue" alt="License: BUSL-1.1"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="docs/configuration.md">Configuration</a> ·
  <a href="docs/api.md">API reference</a> ·
  <a href="docs/architecture.md">Architecture</a> ·
  <a href="#checks">Checks</a>
</p>

## Try it now

**Web, no account:** paste a public GitHub pull request URL at
[veriforge.sieralabs.com/review](https://veriforge.sieralabs.com/review) and
get an evidence-backed review — no signup, no API key.

**CLI, one line** — review your local uncommitted changes before you push:

```bash
npx @sieralabsveriforge/cli review
```

**MCP, for coding agents** — add the stdio server to your MCP client config:

```json
{
  "mcpServers": {
    "veriforge": {
      "command": "npx",
      "args": ["-y", "@sieralabsveriforge/mcp"],
      "env": { "VERIFORGE_BASE_URL": "https://veriforge.sieralabs.com" }
    }
  }
}
```

Reviews are backed by two curated pattern banks — **8,142 Bug Patterns Bank +
4,116 Security Patterns Bank = 12,258 patterns** (live count at
[bank-stats](https://veriforge.sieralabs.com/v1/open/bank-stats), checked
2026-12-20; the banks grow in curation waves, so the live number wins).
Fixture results, TypeScript round 4 ([RESULT-round4.md](RESULT-round4.md),
local model, no pattern-bank material): **8/8 planted bugs caught, 6/6 clean
traps with zero findings**, 18.4 s mean latency.

Veriforge turns a pull request or commit into a structured review result: the
Go platform queues and authorizes the job, the Python AI service analyzes the
submitted excerpts, and the Rust security gateway validates commands and scans
source text — all behind versioned JSON contracts.

**Language coverage, plainly:** the model reviewer reads whatever text you
submit, but the curated Bug Bank seed patterns behind it cover five
programming languages — Go, Rust, TypeScript, JavaScript, and Python — plus
a handful of Markdown, TOML, and YAML patterns. Gno and CSS file types are
recognised by the retriever but ship with no seed patterns, and every other
language gets a model review without Bug Bank pattern hints; they are not
pattern-covered today. The
workspace dependency check covers eight OSV ecosystems (npm, Go, crates.io,
PyPI, Maven, Packagist, NuGet, RubyGems). See
[Limitations](#limitations) for the full list of bounds.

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
  nine exact command strings (listed in the
  [API reference](docs/api.md#command-validation)); every other command is
  denied. It validates intent only — it never executes commands or invokes a
  shell.
- **Scans source with 21 deterministic security rules.** `POST /v1/scan`
  reports heuristic pattern findings: path traversal (an unsanitized path
  source reaching a file open/write/create) plus 20 precision-first rules
  across injection, auth, access control, XSS, deserialization, SSRF,
  crypto misuse, and denial of service. Safe forms such as parameterized
  queries, argument-array process execution, and sanitized HTML are
  deliberately not reported; see the
  [security gateway README](services/security-rust/README.md) for the exact
  rule list and limits.
- **Accepts GitHub webhooks.** Native webhooks verify the HMAC signature,
  bind to a configured tenant/repository identity, and use the event plus a
  SHA-256 body digest for replay semantics. See
  [docs/github-webhooks.md](docs/github-webhooks.md).
- **Installable GitHub App for automatic PR comments.** External repositories
  can install the Veriforge GitHub App (`POST /v1/webhooks/github-app`) to get
  automated PR head review comments routed through the open-review recording
  pipeline. See [docs/github-app.md](docs/github-app.md).
- **Offers one-link open public PR review.** `/review` accepts a pasted public
  GitHub pull request URL without accounts, signup, or API keys. Agents can
  call `POST /v1/open/reviews` with the same URL or a unified diff. Abuse
  protection is layered: a per-IP rate limit, a global hourly/daily budget
  for anonymous reviews (default 60/hour and 300/day, persisted across
  restarts in Compose) so rotating source IPs cannot burn unbounded model
  quota, and anonymous in-flight concurrency caps. Exhaustion returns an
  honest `429` with `Retry-After` and a reason code; authenticated API-key
  requests bypass the anonymous budget. A configurable IP/CIDR allowlist
  (`VERIFORGE_RATE_LIMIT_ALLOWLIST`) exempts owner infrastructure. See
  [docs/api.md](docs/api.md#open-public-review) for limits and honest
  limitations.
  MCP-capable agents can use the `veriforge-mcp` stdio server, and the
  `veriforge` CLI reviews local uncommitted/committed changes from a terminal.
- **Provides a paste-code and diff workspace.** `/workspace` lets you paste
  source code (or open a local text file in the browser) or a unified diff and
  submit it to `POST /v1/open/reviews` without accounts or API keys, with
  verified findings, line-jump navigation, copyable fix prompts, and Markdown
  report export.
- **Runs client-side workspace security checks.** `/workspace` also runs
  deterministic runtime risk checks (secrets, injection sinks, TLS/CORS,
  weak randomness, install scripts) and queries the public OSV.dev API from
  the browser for supported dependency manifests and lockfiles (`package.json`,
  `pnpm-lock.yaml`, `yarn.lock`, `go.mod`, `Cargo.toml`, `requirements.txt`,
  `Pipfile.lock`, `poetry.lock`, `pom.xml`, `build.gradle(.kts)`,
  `composer.json`, `*.csproj`, `packages.lock.json`, `Gemfile.lock`)—sending
  only package names and versions to
  OSV.dev, never source code—either standalone via **Security checks** or in
  parallel with **Run review**.
- **Includes a conversational coding workspace with isolated E2B sandbox execution.**
  `/workspace` also hosts an in-browser project coding panel backed by
  `POST /v1/open/coding/turns`, `GET /v1/open/coding/turns/{job_id}`, and
  `POST /v1/open/coding/run`: project files stay in browser memory, deterministic
  file discovery selects context for the configured model provider, proposed
  writes show line-diff summaries with before/after review before apply, and
  Python 3.11 / Node 20 stdlib runs execute in per-run E2B cloud sandboxes
  (`allow_internet_access=false`, destroyed after each run, 10 s command cap)
  through a server-side Unix-socket broker holding `E2B_API_KEY` (returning
  honest `503` when unconfigured).
- **Shows jobs in the dashboard.** The TypeScript dashboard lists review jobs
  with findings, logs, reproduction steps, and provenance. It runs on a demo
  adapter by default; see [Dashboard](#dashboard-and-demo).

## Architecture

<p align="center">
  <img src="docs/architecture-flow.svg" alt="Clients and GitHub webhooks submit jobs to the Go platform, which calls the Python AI service; the Rust gateway and the dashboard sit alongside" width="100%">
</p>

| Service | Path | Port | Responsibility |
| --- | --- | --- | --- |
| Platform (Go) | `services/platform-go` | 8080 | Review API, job lifecycle, authorization, worker that calls the AI service |
| AI service (Python) | `services/ai-python` | 8090 | `POST /v1/analyze` pipeline, model adapter, redaction, deterministic fallback |
| Security gateway (Rust) | `services/security-rust` | 8091 | Command allowlist validation, 21-rule deterministic source scan, token admin endpoints |
| Dashboard (TypeScript) | `apps/dashboard` | 5173 dev | Operator UI for job lifecycle, findings, and provenance |
| Sandbox broker (Python) | `services/sandbox-runner` | Unix socket | Brokers workspace code runs to per-run E2B cloud sandboxes; holds `E2B_API_KEY` |
| Contracts | `contracts` | — | JSON Schemas shared by every service |

Design rules enforced in code:

1. Services communicate through the versioned contracts in `contracts/`, not
   shared implementation details.
2. Only the Go platform creates review jobs and publishes final findings.
3. Repository code and submitted excerpts are untrusted input: findings are
   validated against the finding schema, and secret-shaped values are
   redacted before publication. Redaction masks sensitive field names,
   credential assignments (for example `token = "..."` or an
   `Authorization` value), known token formats (provider API keys,
   GitHub/GitLab/Slack/AWS/Stripe/Google tokens, JWTs), PEM private keys,
   URL userinfo passwords, and secret-shaped plain string literals —
   high-entropy or secret-bearing values such as
   `const x = "s3cr3tvalue"` — wherever they appear. Placeholder and
   environment-lookup traps (`os.environ["API_KEY"]`,
   `process.env.API_TOKEN`, `"your-api-key-here"`, `"changeme"`) are
   preserved so safe code stays recognisable. Honest limit: shape-based
   masking cannot recognise a low-entropy passphrase with spaces under an
   innocuous name, a short PIN-like literal, a hex string
   indistinguishable from a digest, or a secret split across concatenated
   fragments with no secret-shaped fragment. Never submit excerpts that
   contain real production secrets.
4. Every service exposes `/healthz` and returns structured JSON errors.
5. Resources are bounded: request-size caps, content limits (at most 50
   files and 2,000,000 characters in total; inputs above the single-call
   review budget of 200,000 characters per file and 400,000 in total are
   split automatically into review chunks of at most 400,000 characters
   each, and the split must fit at most 20 chunks — both limits are checked
   independently, and submissions that exceed either are rejected while
   public PR/diff inputs are truncated until both hold), timeouts, and a
   tenant quota (100 submissions by default). Because one job can now
   retain up to roughly 8 MiB of content, durable storage ships safe
   defaults: terminal records are pruned after
   `VERIFORGE_PLATFORM_RETENTION` (default `24h`; explicit `0` disables
   cleanup), retained content is capped by
   `VERIFORGE_PLATFORM_MAX_CONTENT_BYTES` (default 128 MiB, minus the
   authenticated reserve for public admissions), and under capacity
   pressure the oldest terminal records are evicted before admission is
   refused — queued and running jobs are never evicted. Storage usage
   and an 80%-of-cap warning are exposed as `storage` on `/healthz` and
   `/metrics`.

## Quick start

### Self-host in one command (Docker)

Prerequisite: Docker with the Compose plugin. From a fresh clone:

```bash
./scripts/self-host.sh
# then open http://127.0.0.1:8088/review
```

The script generates the two required secrets (platform auth identity and
security-gateway token) into a mode-`0600` `.env.selfhost` file that is
git-ignored, creates a local `.veriforge-data/` directory for durable state,
builds and starts the Compose stack, and waits for the dashboard health
check. It never prints the generated secrets, and re-running it reuses the
existing env file instead of rotating them. The dashboard binds to loopback
only (`127.0.0.1:8088` by default; set `DASHBOARD_PORT` before the first run
to change it) — put your own TLS reverse proxy in front before exposing it
beyond the local host, and set `VERIFORGE_OPEN_TRUSTED_PROXY_COUNT` to your
real trusted hop count (see [Configuration](docs/configuration.md)).

Two honest defaults of a fresh self-host:

- **No model key, no model review.** Without `VERIFORGE_AI_MODEL_API_KEY`
  (export it before the first run, or add it to `.env.selfhost` and re-run
  the script), reviews complete with `model_status: "skipped"` and empty
  findings — that is the deterministic fallback, not a clean bill of health.
  The same applies to the coding workspace without `E2B_API_KEY`: sandbox
  runs return an honest `503`.
- **The operator queue is demo data.** `/review`, `/workspace`, and the
  account pages talk to your local platform, but the operator job queue
  shows the built-in demo adapter (see [Dashboard and demo](#dashboard-and-demo)).

Stop the stack (data and env file are kept) with `./scripts/self-host.sh --down`.
For a hardened production-style deployment instead of a local trial, use the
[Docker staging](#docker-staging) procedure below.

### Local development (four terminals)

Prerequisites: Go 1.27.5 (`services/platform-go/go.mod`), a Rust toolchain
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

### Docker staging

The staging bundle in `docker-compose.staging.yml` builds all four services.
Only the dashboard has a host port, bound to loopback (`127.0.0.1:8088` by
default); platform, AI, and security stay on internal Compose networks.
Loopback-only staging therefore does not depend on the droplet's public
ingress network.

On the staging droplet, add `docker-compose.public.yml` as a second Compose
file. The overlay joins the dashboard to the external `coolify` network and
adds the Traefik labels that serve `https://veriforge.sieralabs.com` with a
Let's Encrypt certificate. Traefik also allows only Cloudflare edge source
ranges on this route, so direct origin requests cannot bypass the forwarding
chain assumed by open-review rate limiting; keep those ranges synchronized
with Cloudflare's published list. The dashboard rebuilds the public forwarding
chain from Cloudflare's edge-controlled `CF-Connecting-IP` header because this
Traefik deployment does not trust incoming `X-Forwarded-For` entries. The
dashboard uses separate listeners: port `8080` remains the loopback operator
entry with the normal host-proxy chain, while Traefik uses port `8081`, which
canonicalizes the public chain to the real client plus one trusted ingress
entry. Platform trusted-proxy configuration therefore does not change when the
overlay is applied or removed. The public listener also marks its requests so
the platform returns pollable non-waiting submissions; callers always receive
a job ID and poll status instead of holding the request open beyond
Cloudflare's edge timeout:

Before rebuilding the dashboard over a running deployment, export the
running build's hashed assets into `apps/dashboard/previous-assets/` so
stale cached HTML keeps working for one generation (exact commands in
`apps/dashboard/Dockerfile`; skip on a first deployment with no running
dashboard). The SPA shell itself is served `no-store`, so this is a
safety net, not a requirement for correctness.

```bash
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml -f docker-compose.public.yml up -d --build
```

Provision the required secrets in a root-owned, mode-`0600` file outside the
repository (the full procedure is in
[Configuration](docs/configuration.md#staging-environment-file)), then render
the topology and start the stack:

```bash
# Safe topology check (does not render secret values):
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml config --no-interpolate

sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml up -d --build
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml ps

dashboard_endpoint=$(sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml port dashboard 8080)
curl --fail "http://${dashboard_endpoint}/healthz"
# {"service":"dashboard","status":"ok"}

sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml down
```

Put TLS and any reverse proxy in front of the dashboard before exposing
staging beyond the local host. The staging default
`VERIFORGE_OPEN_TRUSTED_PROXY_COUNT=1` matches exactly one trusted forwarding
entry. The same count fits both dashboard listeners: port `8080` uses the
normal host-proxy chain, while public port `8081` canonicalizes Cloudflare and
Traefik into one trusted ingress entry. Set the count to the real trusted hop
count, never higher, when the ingress topology differs. The first trusted edge
proxy may replace a client-supplied `X-Forwarded-For` chain with the immediate
client address; every downstream trusted proxy must preserve the received chain
and append its immediate client address. A downstream proxy must not replace
the chain, or public clients would share the proxy rate-limit bucket.

## Example: a review from submit to completion

Start the [local services](#local-development-four-terminals) first (AI on
8090, platform on 8080, gateway on 8091). Export the same generated token you
configured for the platform and gateway, then submit the valid contract
fixture in `tests/fixtures/review-job/valid/basic.json`.

Note: the bearer token passed with `-H` is visible in the local process list
while `curl` runs; on a shared machine, pass it through a private
`curl --config` file instead (see the pattern in
[`services/security-rust/README.md`](services/security-rust/README.md)).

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

`model_status` distinguishes the fallback from a real model review. The
[bearer-token visibility note](docs/api.md#example-submit-and-poll), the
full field list, and the gateway examples are in the
[API reference](docs/api.md).

## Honest coverage reporting

Open-review responses include a `coverage` object with chunk and file counts
(`chunks_total`, `chunks_reviewed`, `chunks_failed`, `files_total`,
`files_reviewed`) plus a `complete` flag and the indexes of any
`failed_chunks`. `complete` is false when the review input was truncated, so
empty findings must not be read as proof the whole change was reviewed — check
`coverage.complete` alongside `model_status`, which separately distinguishes a
skipped or failed model run. Every response also carries an explicit
`truncation` object: the review limits are at most 50 files, 2,000,000
characters, and 20 chunks; public PR/diff inputs over the limits are trimmed
and reported as a **partial review** with the reasons, received-versus-reviewed
file/character/chunk counts, and dropped/partial file names. A partial review
never covers the dropped portion, and no findings in the reviewed portion is
not proof the dropped portion is clean. Under the limits `truncation.partial`
is false and no truncation warning is shown. The chunk and file counts describe the review
input, not the model outcome: large inputs really are split into multiple
review chunks (at most 400,000 characters each, at most 20 chunks), and
`chunks_reviewed` / `chunks_failed` / `failed_chunks` report how each chunk
actually fared. The `/review` dashboard page shows this coverage line next to
the result summary.

## Deterministic citation verification

Every finding must cite the code it is about: the model is asked to return a
verbatim quote of the claimed line as `evidence`, and the platform
machine-checks that quote against the exact content the analyze call
dispatched before the finding is stored or displayed. The check normalizes
whitespace, strips a leading line-number prefix and markdown wrapping, and
treats the `[REDACTED]` markers the model sees in place of secrets as
wildcards, so redacted output still verifies against the real source without
the secret ever being copied anywhere. A finding whose evidence quotes the
claimed line is stored with `citation_verified: true` (and `validated: true`,
which now means citation-validated).

When the quote does not match the claimed line, the platform looks for a
unique match nearby (within five lines, then the whole file) and corrects the
line number; when the quote matches several lines or nothing at all, the
finding is ambiguous or unsupported and is dropped. Drops are never silent:
for a completed review the response coverage carries `citations_verified` and
`citations_dropped` counts — zero counts included, so a review that checked
and found nothing is distinguishable from one that was never checked — and
when anything was dropped the response adds a warning saying so. The
authenticated `GET /v1/reviews/{job_id}` response reports the same counts
and warning for completed jobs whose verification ran. Findings from a review
whose citations could not be checked (for example a queued or running job)
carry no such counts.

## Dashboard and demo

`npm run dev` in `apps/dashboard` starts the Vite dev server on port 5173.
The public one-link review page is `/review`: paste a public GitHub pull
request URL, submit it, and keep the page open while the same-origin
`/v1/open/reviews` API is polled. In development, Vite proxies `/v1/open/*`
to the local platform on `127.0.0.1:8080` unless
`VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET` overrides that target. The page does
not use the operator adapter or any credential state.

By default the operator dashboard uses its built-in demo adapter
(`demoJobs` in `apps/dashboard/src/adapter.ts`), which returns one completed
job — `rvw_8f31d2` for `sieralabs/veriforge` pull request 14 — so you can
explore the queue, finding detail, logs, reproduction, and provenance views
without any backend.

Set `VITE_VERIFORGE_DASHBOARD_ADAPTER=live` with
`VITE_VERIFORGE_API_BASE_URL` and the `VITE_VERIFORGE_*_PATH` variables to
point the dashboard at an HTTP backend that serves the
`dashboard-adapter/v1` contract defined in `apps/dashboard/src/adapter.ts`.

**Demo data is only the operator queue, in every deployment.** The hosted
production site and a self-hosted stack both serve the same dashboard image:
`/review`, `/workspace`, the account pages (`/v1/auth/*`, `/v1/me/*`), and
outcome feedback run live against the platform, while the operator job queue
shows the one built-in demo job because Compose sets no `VITE_*` adapter
variables and the Go platform does not implement `dashboard-adapter/v1`.
Do not read that demo job as production data, and do not expect your real
review jobs to appear in the operator queue. In the Compose topology the
dashboard image is a static nginx host that proxies the same-origin API
routes to the internal platform — `/v1/open/*`, `/v1/auth/*`, `/v1/me/*`,
`/v1/outcomes`, `/v1/missed-findings`, and the GitHub App and billing
webhook endpoints — so those pages work without build-time adapter
configuration. The authenticated `/v1/reviews` API is not proxied.

## Checks

CI (`.github/workflows/ci.yml`) runs seven jobs: Go, Python, Rust,
TypeScript dashboard, TypeScript SDK/MCP/CLI, shared contracts, and integration. Equivalent local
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

# TypeScript SDK, MCP, and CLI packages
npm ci && npm run build && npm test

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
sdk/                       Typed TypeScript client for the open review API
mcp/                       Stdio MCP server exposing open review tools
cli/                       Terminal CLI for local reviews of uncommitted changes
contracts/                 Versioned JSON Schemas (authenticated and open review, eval entry)
docs/                      Architecture, API, configuration, auth, webhooks, ops notes
services/platform-go/      Go platform API, lifecycle store, worker, eval CLI
services/ai-python/        Python analyze service, pipeline, model adapter
services/security-rust/    Rust security gateway (validate, scan, admin tokens)
services/sandbox-runner/   Python E2B sandbox broker (Unix socket, holds E2B_API_KEY)
services/sandbox-boundary/ Rust sandbox-boundary crate (workspace member)
scripts/self-host.sh       One-command local self-host (generates local secrets)
tests/                     Contract fixtures and integration tests
docker-compose.staging.yml Loopback-only staging stack
docker-compose.public.yml  Optional Coolify/Traefik public HTTPS overlay
```

## Limitations

- **Early, small community.** Veriforge is a young project with a small
  maintainer team and no large contributor community yet; there is no
  `CONTRIBUTING` guide, support SLA, or stability guarantee. Expect rough
  edges, and verify findings before acting on them.
- **Source-available license.** Veriforge is BUSL-1.1, not open source;
  bug bank and security bank data are excluded. See [License](#license).
- **Language coverage is bounded.** Bug Bank seed patterns cover Go, Rust,
  TypeScript, JavaScript, and Python, plus a handful of Markdown, TOML, and
  YAML patterns; Gno and CSS are recognised file types with no seed
  patterns shipped. Other languages still get a model review, but without
  pattern hints. The workspace OSV dependency check covers eight ecosystems —
  npm (`package.json`, `pnpm-lock.yaml`, `yarn.lock`), Go (`go.mod`), crates.io
  (`Cargo.toml`), PyPI (`requirements.txt`, `Pipfile.lock`, `poetry.lock`),
  Maven (`pom.xml`, `build.gradle`, `build.gradle.kts`), Packagist
  (`composer.json`), NuGet (`*.csproj`, `packages.lock.json`), and RubyGems
  (`Gemfile.lock`) — and only pinned or single-minimum versions are queried.
  Entries that cannot be resolved from the file alone (BOM- or centrally
  managed versions, unresolved variables, Gradle version catalogs, Composer
  platform packages) are reported as skipped rather than guessed; other
  manifests and ecosystems are not checked.
- **Reviews are size-capped and truncation is partial.** At most 50 files,
  2,000,000 characters, and 20 chunks per review. Authenticated submissions
  over the limits are rejected; public PR/diff inputs are trimmed and
  reported as a partial review (see
  [Honest coverage reporting](#honest-coverage-reporting)). A partial review
  never covers the dropped portion.
- **Anonymous open review has a global budget.** Unauthenticated reviews are
  capped per IP (default 30/hour) and globally across all IPs (default
  60/hour and 300/day, plus in-flight concurrency caps), so the public
  endpoint can return `429` when the budget is exhausted. Authenticated
  API-key traffic bypasses the anonymous budget. Self-hosters can tune
  these caps (the global budget and concurrency caps can be disabled with
  `0`; the per-IP limit can be raised but not disabled); the defaults bound
  model spend, not review quality.
- **Redaction is shape-based, not a guarantee.** Secret masking recognises
  known token formats, credential assignments, PEM keys, and secret-shaped
  literals, but cannot recognise a low-entropy passphrase under an innocuous
  name, a short PIN-like literal, a hex string indistinguishable from a
  digest, or a secret split across concatenated fragments. Never submit
  excerpts containing real production secrets.
- **Sandbox runs need E2B and are narrow.** Workspace code execution runs
  only Python (`.py`) and Node (`.js`/`.mjs`) entrypoints, standard library
  only, no internet, with a 10-second command cap, in a fresh E2B cloud
  sandbox per run. Without `E2B_API_KEY` (or when the broker or runtime is
  unavailable) runs return an honest `503`; nothing executes on the
  Veriforge host itself.
- **Model reviews are opt-in.** Without `VERIFORGE_AI_MODEL_API_KEY` (or
  without excerpts in the job), the AI service returns `completed` with
  empty findings via the deterministic fallback. Empty findings therefore
  do not prove a change is defect-free. An optional fallback model
  (`VERIFORGE_AI_FALLBACK_MODEL_NAME` + key, intended for Muse Spark
  Contributor) runs only after the primary model times out; it is inert
  unless both are configured and is never the default review path.
- **Dashboard live mode needs a `dashboard-adapter/v1` backend.** In this
  repository only the dashboard defines that contract; the Go platform
  returns the `review-result` contract instead. Compose sets no `VITE_*`
  variables, so the operator queue shows demo data in local, self-hosted,
  and hosted deployments alike, even though `/review`, `/workspace`, and
  the account pages are live (see [Dashboard and demo](#dashboard-and-demo)).
- **The Rust gateway is not a SAST tool.** Command validation is an
  exact-match allowlist of nine command strings; the gateway checks command
  intent only and never executes commands. Source scanning (`/v1/scan`) is
  21 heuristic, statement-oriented pattern rules (path traversal plus 20
  rules across injection, auth, access control, XSS, deserialization,
  SSRF, crypto misuse, and denial of service), not a dataflow analysis, a
  SAST tool, or a general security scanner: it recognizes fixed sink and
  configuration shapes, can miss flows it does not model (for example a
  dangerous value built in one statement and used in another), and can
  over-report intentional configurations. An empty scan result is not
  proof that source is safe.
- **Production bug-bank retrieval combines 0G neural embeddings + zero-cost
  IDF-BM25 Hybrid RRF with automatic fail-open to local deterministic hashed
  n-grams.** Setting `VERIFORGE_BUGBANK_ENABLED=true` enables pre-model
  retrieval over compressed production entries (`class` / `trigger` /
  `guard-missing` / `example` / `trap`, ~60–90 tokens each; curated entries also
  carry `category` / `root_cause` / `fix_example`, capped at 5 entries / ~750
  tokens; offline provenance is never sent in prompts). The binary/local default
  remains opt-in `false`, while `docker-compose.staging.yml` enables it by
  default (overridable to `false`). When enabled, the platform merges an
  embedded reviewed seed shipped in the binary (8,142 entries: 2 adjudicated
  Markdown + 8,081 promoted public PR-review patterns + 59 adjudicated
  bug-report patterns) with any optional on-disk entries under
  `<VERIFORGE_EVAL_DATASET_DIR>/production/` (on-disk entries win on ID
  collision). The hosted deployment enables the optional 0G
  `qwen3-embedding-8b` embedding layer (4096-dim) paired with in-process
  IDF-BM25 Hybrid RRF reranking (`source=0g-embed+hybrid`); a fresh
  self-host does not — `VERIFORGE_BUGBANK_0G_EMBED_ENABLED` defaults to
  `false` in Compose, so retrieval uses the local deterministic 384-dim
  `HashedNGramEmbedder` until an operator configures a 0G key and enables
  it. Either way retrieval fails open to the local embedder whenever
  external embedding is disabled, errors, times out, or reaches the monthly
  list-price budget cap.
  Measurement/held-out fixtures are strictly excluded at both load and
  retrieval time.
- **Storage retention is bounded by default.** The Compose stack stores
  durable state in the dataset volume: terminal jobs are pruned after
  `VERIFORGE_PLATFORM_RETENTION` (default `24h`; explicit `0` disables
  age-based cleanup), at most 1,000 records and 128 MiB of retained content
  are kept, and under capacity pressure the oldest terminal records are
  evicted before new work is refused — queued and running jobs are never
  evicted. Without a state path (plain local binary runs) lifecycle state
  is in-memory only: 30-minute retention, 10,000-entry cap, lost on
  restart. Gateway token revocation is process-local; the AI service
  listens unauthenticated, so deployments must keep it on
  loopback/internal networks behind their own TLS and auth. The Compose
  stack has no TLS termination — add a reverse proxy before exposing it
  beyond loopback.

## Documentation

- [Configuration](docs/configuration.md) — every environment variable, its
  default, and the staging secret procedure
- [API reference](docs/api.md) — endpoints, contracts, allowlist, and examples
- [Architecture](docs/architecture.md) — service boundaries and data flow
- [Authorization and tenancy](docs/authz-tenancy.md)
- [Dashboard adapter](docs/dashboard-adapter.md)
- [GitHub webhooks](docs/github-webhooks.md)
- [Go platform persistence](docs/platform-go-persistence.md)
- [Provenance](docs/provenance.md)
- [Ops staging hardening](docs/ops-staging-hardening.md)
- [Security gateway README](services/security-rust/README.md)
- [Eval CLI README](services/platform-go/eval/README.md)
- [Evaluation results](https://veriforge.sieralabs.com/eval) — dated snapshot measurements (first-catch recall, held-out replay, round 4 fixture sets), rendered from 

## License

Veriforge is licensed under the [Business Source License 1.1](LICENSE)
(BUSL-1.1), Licensor SIERA Labs. Non-production and non-commercial use is
permitted under the Additional Use Grant in the LICENSE file; production or
commercial use, including running a competing hosted code review service,
requires a commercial license. On the Change Date (19 December 2030) the
Licensed Work converts to Apache License 2.0.

**Bug data and security data are not included.** The bug bank is a curated
collection of bug patterns accumulated from real code review comments
(category, root cause, fix shape, and trap). The security bank (sec bank) is
a separate curated collection of security-bug patterns accumulated from
security advisories, CVEs, and security reviews. Both are accumulated data
assets built over time, not part of the licensed code. They are used to
serve paying customers, and our own reviews, through the Veriforge service
and its API, MCP server, SDK, and CLI as a paid offering; the data itself is
not licensed, sold, or extractable. The bug bank, the security
bank (sec bank), pattern seeds, embeddings and indexes, trap and held-out
data, and accumulated review/outcome data are not part of the Licensed Work
and are not licensed under BUSL-1.1, Apache 2.0, or any open source license.
All rights in that data are reserved by SIERA Labs. Using Veriforge through
its API, MCP server, SDK, CLI, GitHub App, or hosted service does not grant
any right to extract, copy, or reconstruct the bug bank or the security
bank. See the Excluded Data section in [LICENSE](LICENSE).
