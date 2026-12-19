# Configuration

Every service reads its settings from environment variables at startup.
Security-critical values fail closed: an unknown auth mode, a port outside
1–65535, or a missing required token stops the process instead of falling back
to something permissive. A few operational values instead fall back to a safe
default when invalid — for example an unparsable timeout uses the default,
and `VERIFORGE_GITHUB_TRUSTED_RELAY_FRESHNESS` enables the relay timestamp
check only for `1`, `true`, or `yes` (case-insensitive, surrounding
whitespace ignored; any other value selects native verification without
that check, so a typo silently leaves native deliveries accepted). This page lists the variables the services
read and the defaults applied when they are unset.

For a local trial, `scripts/self-host.sh` generates the required secrets
into a git-ignored, mode-`0600` `.env.selfhost`, points
`VERIFORGE_EVAL_DATASET_DIR` at a local `.veriforge-data/` directory, and
starts the Compose stack on loopback; see the README
[Quick start](../README.md#self-host-in-one-command-docker). The rest of
this page describes the variables themselves and the hardened staging
procedure.

The staging bundle in `docker-compose.staging.yml` passes through a large
subset of the variables below from the env file: platform auth identities,
the AI analyze URL, the model base URL/name/API key/timeout (plus the
optional fallback model), the security tokens, the eval dataset directory,
the production bug-bank flags (including the optional 0G embedding, 0GM-2.0,
and reranker layers, all defaulting to off except
`VERIFORGE_BUGBANK_ENABLED`, which defaults to `true` in Compose), the
retention and capacity settings (`VERIFORGE_PLATFORM_RETENTION`,
`VERIFORGE_PLATFORM_MAX_JOBS`, `VERIFORGE_PLATFORM_MAX_CONTENT_BYTES`), the
open-review rate/budget/wait settings, the GitHub App and GitHub OAuth
settings, the Dodo billing settings, and `E2B_API_KEY` for the sandbox
broker. Durable state is on in Compose: `VERIFORGE_PLATFORM_STATE_PATH` is
fixed inside the dataset volume, so jobs survive container recreates and
terminal records are pruned after the retention default of `24h`. Other
values are fixed literals in the Compose file — platform auth mode
`enforced`, platform port `8080`, the service ports, and
`VERIFORGE_LOG_LEVEL` `INFO` — so setting those in the staging env file
does not change the containers; use a Compose override to change them.
The native (non-App) GitHub webhook variables
(`VERIFORGE_GITHUB_WEBHOOK_SECRET`,
`VERIFORGE_GITHUB_ALLOWED_REPOSITORIES`,
`VERIFORGE_GITHUB_WEBHOOK_TENANT`) are **not** passed through by Compose:
to enable native webhooks, add them to the platform environment in a
Compose override (setting them in `staging.env` alone does not pass them
into the container), and place a TLS reverse proxy that both publishes its
TLS port externally and joins a network that also reaches the platform on
port 8080, route `POST /v1/webhooks/github` through it, and publish only
the proxy — the platform publishes no port and sits on internal networks. The installable GitHub App webhook
(`POST /v1/webhooks/github-app`) is proxied by the dashboard nginx and
needs its `VERIFORGE_GITHUB_APP_*` settings plus externally reachable
ingress: base Compose publishes the dashboard only on loopback, so GitHub
deliveries also require a TLS reverse proxy in front of it or the public
ingress overlay (`docker-compose.public.yml`).

## Platform (`services/platform-go`)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_PLATFORM_AUTH_IDENTITIES` | Yes | — | JSON array of `{token, id, tenant_id, repository, role}` identities |
| `VERIFORGE_PLATFORM_AUTH_MODE` | No | `enforced` | `enforced` or `dogfood`; other values are rejected |
| `VERIFORGE_PLATFORM_PORT` | No | `8080` | Listen port (1–65535) |
| `VERIFORGE_PLATFORM_QUOTA_PER_TENANT` | No | `100` | Admitted submissions per tenant for the life of the process; completion, cancellation, and retention cleanup do not return quota, and the count restarts at zero on process restart (the 101st submission at the default returns 403 until restart) |
| `VERIFORGE_PLATFORM_STATE_PATH` | No | unset | Private JSON snapshot path for durable lifecycle state |
| `VERIFORGE_PLATFORM_MAX_JOBS` | No | `1000` | Retained records when durable state is enabled; under capacity pressure the oldest terminal records are evicted before admission is refused (queued/running records are never evicted), and only a store with no evictable terminal record returns `409 lifecycle_capacity_exceeded` with guidance |
| `VERIFORGE_PLATFORM_MAX_CONTENT_BYTES` | No | `134217728` (128 MiB) | Aggregate byte cap for retained review source excerpts and metadata; both memory-backed and durable admission evict the oldest terminal records under pressure before refusing new work. Public admissions reserve 10% of this budget for authenticated work, capped at 32 MiB, and may only evict public terminal records. Storage usage, the effective retention, and an 80%-of-cap warning are exposed as `storage` on `/healthz`, `/readyz`, and `/metrics` and logged once per threshold crossing |
| `VERIFORGE_PLATFORM_RETENTION` | No | `24h` | Retention for terminal records in durable mode, e.g. `24h` or `168h`; cleanup is ON by default and runs on access and mutation, removing only completed, cancelled, and exhausted-failed records past their cutoff (queued/running records are never pruned). Set an explicit `0` to disable age-based cleanup. Without durable state the in-memory 30-minute retention stays in effect |
| `VERIFORGE_AI_ANALYZE_URL` | No | `http://ai:8090/v1/analyze` | AI analyze endpoint used by the worker |
| `VERIFORGE_AI_ANALYZE_TIMEOUT` | No | derived (690s at defaults) | End-to-end analyze deadline, e.g. `90s` |
| `VERIFORGE_GITHUB_WEBHOOK_SECRET` | Webhook only | — | HMAC secret for `POST /v1/webhooks/github` |
| `VERIFORGE_GITHUB_ALLOWED_REPOSITORIES` | Webhook only | — | Comma-separated `org/repo` allowlist |
| `VERIFORGE_GITHUB_WEBHOOK_TENANT` | Webhook only | — | Tenant that owns webhook-accepted jobs |
| `VERIFORGE_GITHUB_WEBHOOK_MAX_SKEW` | No | `5m` | Trusted-relay timestamp window |
| `VERIFORGE_GITHUB_TRUSTED_RELAY_FRESHNESS` | No | `false` | Require a fresh signed relay timestamp; only `1`, `true`, or `yes` (case-insensitive) enable it |
| `VERIFORGE_GITHUB_WEBHOOK_CONTEXT_ENABLED` | No | `true` | Fetch bounded full modified source files and related sibling/relative-import context at the PR head SHA via GitHub Contents API (fail-open, secret-masked, redirect-blocked); set to `false` or `0` for diff-only mode |
| `VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILES` | No | `12` | Maximum repository context files fetched per webhook PR review (clamped to `1..20`) |
| `VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_FILE_BYTES` | No | `65536` | Maximum decoded byte size per fetched context file (64 KiB default; clamped to `1..100000`) |
| `VERIFORGE_GITHUB_WEBHOOK_CONTEXT_MAX_TOTAL_BYTES` | No | `393280` | Maximum aggregate byte budget across fetched context files per PR review (384 KiB default; clamped to `1..1048576`) |
| `VERIFORGE_GITHUB_WEBHOOK_CONTEXT_TIMEOUT` | No | `8s` | Timeout budget for fetching PR repository context from GitHub (clamped to `<= 30s` on async `POST /v1/webhooks/github-app`, and capped at `4s` on synchronous `POST /v1/webhooks/github` to stay within webhook delivery deadlines; fail-open on expiry) |
| `VERIFORGE_GITHUB_WEBHOOK_TOKEN` | No | unset | Optional GitHub API bearer token enabling PR repository context enrichment on `POST /v1/webhooks/github` when context fetching is enabled (`POST /v1/webhooks/github-app` uses its installation token automatically) |
| `VERIFORGE_GITHUB_WEBHOOK_API_BASE` | No | `https://api.github.com` | GitHub API base URL used exclusively with `VERIFORGE_GITHUB_WEBHOOK_TOKEN` (must be HTTPS, or loopback HTTP for local testing; isolated from `VERIFORGE_GITHUB_APP_API_BASE` — operators on GitHub Enterprise Server must set this explicitly rather than relying on `VERIFORGE_GITHUB_APP_API_BASE`) |
| `VERIFORGE_EVAL_DATASET_MAX_ENTRIES` | No | `10000` | Cap on recorded eval dataset entries (`0` disables; invalid values fall back to the default; at the cap, further recordings receive 503) |
| `VERIFORGE_EVAL_COMPARATOR_AUTHORS` | No | `coderabbitai[bot],devin-ai-integration[bot]` | Comma-separated external reviewer bots whose PR comments feed the bug bank |
| `VERIFORGE_BUGBANK_ENABLED` | No | `false` locally, `true` in staging Compose | Flag enabling pre-model retrieval from the production bug bank (`1`, `true`, or `yes`, case-insensitive); binary/local default `false` injects nothing, while `docker-compose.staging.yml` defaults to `true` (overridable to `false` in the staging env) |
| `VERIFORGE_BUGBANK_PRODUCTION_DIR` | No | `<VERIFORGE_EVAL_DATASET_DIR>/production` | Optional directory of on-disk production bug-bank JSON files (`contracts/bug-bank-entry.schema.json`); when retrieval is enabled, valid on-disk entries are merged with the embedded reviewed seed (on-disk entries win on ID collision), missing or empty directories still serve the embedded seed, and measurement/held-out paths or entries are rejected |
| `VERIFORGE_BUGBANK_MIN_SIMILARITY` | No | `0.25` | Minimum cosine similarity in `(0, 1]` required before a production bug-bank entry is injected; diffs below the floor receive zero injections |
| `VERIFORGE_BUGBANK_MAX_ENTRIES` | No | `5` | Maximum compressed bug-bank entries injected per review call (deduplicated by bug class); accepted values are `1..5`, and invalid or out-of-range values fall back to `5` |
| `VERIFORGE_BUGBANK_MAX_TOKENS` | No | `750` | Maximum estimated prompt tokens across injected bug-bank entries per review call; accepted values are `1..750`, and invalid or out-of-range values fall back to `750` |
| `VERIFORGE_BUGBANK_HYBRID_RERANK_ENABLED` | No | `true` | Enables zero-cost in-process IDF-BM25 + Reciprocal Rank Fusion code-symbol reranking (`<1 ms`, `$0`) over `0g-embed` top-K recall candidates (`0g-embed+hybrid`); set to `false` or `0` to keep raw embedding order |
| `VERIFORGE_OPEN_RATE_LIMIT_PER_IP` | No | `30` | Open review submissions admitted per client IP in each window |
| `VERIFORGE_OPEN_RATE_WINDOW` | No | `1h` | Sliding per-IP open review rate-limit window, e.g. `10m` |
| `VERIFORGE_OPEN_BUDGET_HOURLY` | No | `60` | Global cap on anonymous (unauthenticated, non-allowlisted) open reviews admitted per rolling hour across all source IPs, so IP rotation cannot burn unbounded model quota; `0` disables, invalid values fall back to `60`. Exhaustion returns `429 open_budget_exhausted_hourly` with `Retry-After` |
| `VERIFORGE_OPEN_BUDGET_DAILY` | No | `300` | Global cap on anonymous open reviews admitted per rolling 24 hours; `0` disables, invalid values fall back to `300`. Exhaustion returns `429 open_budget_exhausted_daily` with `Retry-After` |
| `VERIFORGE_OPEN_BUDGET_GLOBAL_CONCURRENCY` | No | `8` | Maximum anonymous open reviews in flight (preparing, queued, or running) across all IPs; `0` disables. Saturation returns `429 open_concurrency_limit` |
| `VERIFORGE_OPEN_BUDGET_PER_IP_CONCURRENCY` | No | `2` | Maximum anonymous open reviews in flight per client IP; `0` disables. Saturation returns `429 open_concurrency_limit` |
| `VERIFORGE_OPEN_BUDGET_STATE_PATH` | No | unset (process-local) | File persisting anonymous budget charge timestamps atomically at mode `0600` so hourly/daily caps survive container recreates; staging Compose sets it inside the persistent dataset volume. A corrupt or unwritable file fails closed for anonymous requests (`503 open_budget_unavailable`); authenticated API-key and allowlisted traffic bypass the anonymous budget entirely |
| `VERIFORGE_RATE_LIMIT_ALLOWLIST` | No | `159.89.197.202,localhost` | Comma-separated IPs/CIDRs (plus the `localhost` token) with unlimited open-review access; invalid entries are ignored. The exemption applies only to direct clients or trusted proxy chains, not to requests carrying untrusted `X-Forwarded-For` headers |
| `VERIFORGE_OPEN_REVIEW_RECORDINGS_DIR` | No | `/var/lib/veriforge/eval-dataset/open-reviews` | Durable open-review recording directory used for terminal status fallback after lifecycle eviction and for recorder recovery after restart; records are operational/eval data and are never loaded into reviewer prompts. Staging Compose runs a one-shot `recording-init` container that creates this bind-mounted directory, assigns it and any existing recordings to platform UID/GID `10001`, and enforces mode `0700` before the platform starts |
| `VERIFORGE_OPEN_REVIEW_RECORDINGS_MAX_BYTES` | No | `268435456` | Total byte cap for open-review recordings; the oldest records are evicted when the cap or the fixed 10,000-file cap is exceeded, and invalid values fall back to the default |
| `VERIFORGE_OPEN_REVIEW_WAIT_TIMEOUT` | No | `10m` | Default synchronous wait for one open review, capped at `15m` |
| `VERIFORGE_OPEN_AUTH_RESERVED_JOBS` | No | `10% of the job capacity, minimum 1, maximum 100` | Lifecycle slots unavailable to new open-review admissions so authenticated tenants retain capacity; explicit values are clamped to leave one open slot when capacity is positive |
| `VERIFORGE_OPEN_PREPARATION_CONCURRENCY` | No | `4` | Maximum simultaneous open-review input preparations; accepted values are `1` through `32`, invalid or larger values fall back to `4`, and excess requests receive retryable 503 responses |
| `VERIFORGE_OPEN_TRUST_X_FORWARDED_FOR` | No | `false` | Trust the `X-Forwarded-For` chain for open rate limiting; Compose sets this only because the platform port is not host-published |
| `VERIFORGE_OPEN_TRUSTED_PROXY_COUNT` | No | `0` locally, `1` in staging Compose | Number of trusted forwarding entries skipped from the right side of the `X-Forwarded-For` chain. Staging dashboard nginx keeps one trusted host/TLS proxy entry on operator port `8080` and canonicalizes public port `8081` to the Cloudflare client plus one trusted ingress entry, so the same count fits base and public deployments. Increase this only when additional trusted proxies append entries, and never beyond the actual trusted hop count. The first trusted edge proxy may replace a client-supplied `X-Forwarded-For` chain with the immediate client address; every downstream trusted proxy must preserve the received chain and append its immediate client address. A downstream proxy must not replace the chain, or public clients would share the proxy rate-limit bucket. When forwarding is trusted and the chain has exactly one private or link-local hop, the platform treats it as Docker's loopback host proxy and classifies the caller as localhost; longer chains are still resolved as client addresses, so spoofed entries cannot use that localhost classification |

`VERIFORGE_PLATFORM_AUTH_IDENTITIES` is a JSON array; each identity binds a
token to one principal, tenant, and repository:

```json
[{"token":"replace-with-a-generated-secret","id":"staging-user","tenant_id":"staging-tenant","repository":"org/repo","role":"owner"}]
```

Valid roles are `owner`, `operator`, `reviewer`, and `service`.

Missed-finding adjudication and export additionally require a separate identity bound to the `open` tenant and the recorded repository with the `owner` or `operator` role; the staging example above (tenant `staging-tenant`) cannot use the missed-findings page. Provision one alongside it, for example `{"token":"replace-with-a-generated-secret","id":"staging-missed-owner","tenant_id":"open","repository":"org/repo","role":"owner"}`.

Each submitted open review is atomically rewritten as one `open-<job>.json` record containing the PR URL, repository, findings, timestamps, model status and model identifier, and public CodeRabbit review comments when present (with one two-minute retry after an empty fetch). Comparator comments are retained for comparison only: they enter the bug bank only after an owner or operator confirms the candidate and explicitly exports it. In staging the default directory is inside the existing eval-dataset bind mount and must be writable by UID 10001.

Production bug-bank retrieval (`VERIFORGE_BUGBANK_ENABLED=true`, binary default `false`, staging Compose default `true` and overridable to `false`) merges the embedded reviewed seed shipped in the platform binary (7858 entries: 2 adjudicated Markdown + 7797 promoted public PR-review patterns + 59 adjudicated bug-report patterns) with any validated `bank: "production"` entries in `VERIFORGE_BUGBANK_PRODUCTION_DIR` (optional; on-disk entries win on ID collision so operators can override a seed, and no host directory is required). It never reads the eval-dataset root `vb-*.json` fixtures, `open-reviews/`, `missed-findings/`, or any measurement/held-out bank. Entries use a brutally compressed format (`class`, `trigger`, `guard_missing`, `example`, `trap`, ~60–90 tokens each); curated entries additionally carry `category` (fixed taxonomy), `root_cause`, and `fix_example` together (~110–150 tokens), all 7858 embedded seed entries are curated, while operator-supplied legacy entries may omit all three; offline `provenance` is stored in seed/on-disk metadata only and never included in model prompts. By default, embeddings are computed locally with a zero-dependency deterministic 384-dim signed hashed n-gram TF vector (`HashedNGramEmbedder`, L2-normalized) behind the `bugbank.Embedder` interface — this is not a neural embedding model, and no paid embedding API is called. The optional 0G neural embedding layer (`VERIFORGE_BUGBANK_0G_EMBED_ENABLED`, default `false` in Compose; the hosted deployment enables it) adds external embedding recall with hybrid reranking and fails open to the local embedder on error, timeout, or monthly budget cap.

**Rollback note for durable snapshots:** if `VERIFORGE_PLATFORM_STATE_PATH` is set and a Markdown-, CSS-, or JavaScript-assisted review has been persisted, rolling back to a pre-sanitizer platform binary predating Markdown/CSS/JavaScript bug-bank support will fail snapshot load at startup because those older binaries reject `language: "Markdown"`, `language: "CSS"`, or `language: "JavaScript"` in `jobs.<id>.open_input.bug_bank.entries` (setting `VERIFORGE_BUGBANK_ENABLED=false` does not rewrite metadata already on disk; binaries with the snapshot sanitizer drop unknown `bug_bank` languages on snapshot load so rolling back to a sanitizer-enabled pre-CSS binary does not block startup). Before starting an older pre-sanitizer binary against an existing snapshot, stop the platform and either remove the snapshot file or strip `Markdown`, `CSS`, `JavaScript`, and `TOML` entries (removing `open_input.bug_bank` when no entries remain):

```bash
install -m 0600 /dev/null "$VERIFORGE_PLATFORM_STATE_PATH.tmp" && \
jq 'if .jobs then .jobs |= map_values(if .open_input.bug_bank? then .open_input.bug_bank.entries |= ((. // []) | map(select(.language != "Markdown" and .language != "CSS" and .language != "JavaScript" and .language != "TOML"))) | if (.open_input.bug_bank.entries | length) == 0 then del(.open_input.bug_bank) else . end else . end) else . end' \
  "$VERIFORGE_PLATFORM_STATE_PATH" > "$VERIFORGE_PLATFORM_STATE_PATH.tmp" && \
mv "$VERIFORGE_PLATFORM_STATE_PATH.tmp" "$VERIFORGE_PLATFORM_STATE_PATH"
```

The staging Compose bundle (`docker-compose.staging.yml`) does not set `VERIFORGE_PLATFORM_STATE_PATH`, so it keeps no lifecycle snapshot and needs no migration on rollback.

Without `VERIFORGE_PLATFORM_STATE_PATH`, lifecycle state is process-local:
jobs are retained for 30 minutes after their last update, capped at 10,000
entries; under count or retained-content capacity pressure a new admission can evict a terminal record
before its 30 minutes are up. With a state path, writes use a `0600` temporary file with atomic
replacement, running jobs are re-queued on restart, and generation tokens
reject stale workers. The platform has no host/bind setting: it listens on all
interfaces (`Addr: ":8080"` in `services/platform-go/main.go`), so put it on a
trusted network or block the port at the firewall.

## AI service (`services/ai-python`)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_AI_HOST` | No | all interfaces | Bind address; set `127.0.0.1` for local runs |
| `VERIFORGE_AI_PORT` | No | `8090` | Listen port (1–65535) |
| `VERIFORGE_LOG_LEVEL` | No | `INFO` | Python logging level |
| `VERIFORGE_AI_MODEL_API_KEY` | For model reviews | empty | Empty means inert: deterministic fallback, `model_status: "skipped"` |
| `VERIFORGE_AI_MODEL_BASE_URL` | No | `https://api.meta.ai/v1` | Model provider base URL |
| `VERIFORGE_AI_MODEL_NAME` | No | `muse-ember-1.1` | Model name sent to the provider |
| `VERIFORGE_AI_MODEL_TIMEOUT_SECONDS` | No | `300` | Provider socket timeout (clamped to the 3570s provider cap) |
| `VERIFORGE_AI_FALLBACK_MODEL_NAME` | For fallback model | empty | Fallback model name (intended for Muse Spark Contributor). Inert unless this AND `VERIFORGE_AI_FALLBACK_MODEL_API_KEY` are set; there is no hardcoded default |
| `VERIFORGE_AI_FALLBACK_MODEL_API_KEY` | For fallback model | empty | Fallback provider key. Never passed to the platform container |
| `VERIFORGE_AI_FALLBACK_MODEL_BASE_URL` | No | primary base URL | Fallback provider base URL; must pass the same HTTPS/origin validation as the primary |
| `VERIFORGE_AI_FALLBACK_MODEL_TIMEOUT_SECONDS` | No | primary timeout | Fallback provider socket timeout (same grammar and clamp as the primary) |

The fallback model runs only after primary timeout exhaustion (adapter
`model_timeout` classification or the pipeline queue timeout), never on
other model errors, and never as the default review path. When it is
configured, the platform also learns of it through
`VERIFORGE_AI_FALLBACK_MODEL_NAME` (name and timeout only — never the key)
so its derived analyze deadline covers the extra attempt.

The AI service has no built-in authentication. Keep it on loopback or an
internal network, as the Compose file does.

In the separate-terminal local setup, set
`VERIFORGE_AI_MODEL_TIMEOUT_SECONDS` to the same value in the platform
process as in the AI service: the platform derives its analyze deadline from
its own copy of the variable, so raising it only in the AI terminal leaves
the worker deadline at the default and it can abandon a still-valid provider
call. (Staging Compose already passes the value to both services.)
Alternatively set `VERIFORGE_AI_ANALYZE_TIMEOUT` in the platform process to
cover two provider attempts plus transport. If that override is already set
(for example `690s`), it wins over the derived deadline, so unset it or
raise it to cover the provider budget — for a 1200-second provider timeout
the derived deadline is 2490 seconds.

## Security gateway (`services/security-rust`)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_SECURITY_TOKEN` | Yes | — | Bearer token for `/v1/validate` and `/v1/scan` |
| `VERIFORGE_SECURITY_ADMIN_TOKEN` | No | empty = disabled | Bearer token for `/v1/admin/token/*` |
| `VERIFORGE_SECURITY_HOST` | No | `127.0.0.1` | Bind address (Compose sets `0.0.0.0` inside the network) |
| `VERIFORGE_SECURITY_PORT` | No | `8091` | Listen port (1–65535) |

Tokens must be non-empty visible ASCII without whitespace, at most 512
bytes. The gateway fails closed at startup when the token is missing or
invalid, compares tokens in constant time, and never logs or returns them.
Leave `VERIFORGE_SECURITY_ADMIN_TOKEN` empty to disable the admin endpoints.

## Dashboard and Compose

| Variable | Where | Purpose |
| --- | --- | --- |
| `VITE_VERIFORGE_DASHBOARD_ADAPTER` | Dashboard build/dev | `live` selects the HTTP adapter; unset uses demo data |
| `VITE_VERIFORGE_API_BASE_URL` | Dashboard build/dev | Base URL for the live adapter |
| `VITE_VERIFORGE_OPEN_REVIEW_PROXY_TARGET` | Dashboard dev | Vite proxy target for same-origin `/v1/open/*` and `/v1/missed-findings` calls (default `http://127.0.0.1:8080`); non-loopback targets must use HTTPS because missed-finding requests carry bearer tokens |
| `VITE_VERIFORGE_REVIEWS_PATH`, `VITE_VERIFORGE_CANCEL_PATH`, `VITE_VERIFORGE_RETRY_PATH`, `VITE_VERIFORGE_LOGS_PATH`, `VITE_VERIFORGE_REPRODUCTION_PATH`, `VITE_VERIFORGE_PROVENANCE_PATH` | Dashboard build/dev | Adapter paths; `:jobId` is substituted per job |
| `DASHBOARD_PORT` | Compose | Host loopback port for the dashboard (default `8088`) |
| `COMPOSE_PROJECT_NAME` | Compose | Compose project name (default `veriforge-staging`) |
| `VERIFORGE_EVAL_DATASET_DIR` | Compose | Host directory for the eval bug-bank dataset |
| `VCS_REF` | Compose builds | Image revision label (`org.opencontainers.image.revision`) |

Vite `VITE_*` variables are baked in at build time; the staging Compose
service does not set them, so the operator job queue serves demo data in
every Compose deployment, hosted or self-hosted, while `/review`,
`/workspace`, and the account pages run live against the platform (see
[Dashboard and demo](../README.md#dashboard-and-demo)).

## Staging environment file

Staging requires `VERIFORGE_SECURITY_TOKEN` and
`VERIFORGE_PLATFORM_AUTH_IDENTITIES`; both fail the Compose render when unset.
Provision secrets in a root-owned, mode-`0600` file outside the repository, as
required by [ops-staging-hardening.md](ops-staging-hardening.md). Do not put
staging tokens in a repository `.env` (a plain `cp` creates it mode `0644`
under a typical umask):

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
```

Run Compose with `sudo`: the env file is root-owned and mode `0600`, and the
Compose CLI reads `--env-file` itself before talking to the daemon. Validate
in two steps — first that the required values are actually set (this fails
without printing secret values), then a topology render:

```bash
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml config --quiet
sudo docker compose --env-file /etc/veriforge/staging.env -f docker-compose.staging.yml config --no-interpolate
```

The `--no-interpolate` render alone does not establish that the required
`${VAR:?...}` values are set, because it skips those checks; the interpolated
`config --quiet` step is what validates them.

See [`.env.example`](../.env.example) for the staging defaults.
