# Veriforge GitHub App

`POST /v1/webhooks/github-app` powers an installable GitHub App flow so any external repository (public or private) that installs the app receives automatic Veriforge review comments on pull request heads.

Unlike the operator-allowlisted `POST /v1/webhooks/github` endpoint (see [docs/github-webhooks.md](github-webhooks.md)), the GitHub App endpoint requires no repository allowlist and no installation database.

## Architecture

### Stateless signed-payload authority

- GitHub signs every webhook delivery with `X-Hub-Signature-256` (HMAC-SHA256 over the exact raw request body, capped at 1 MiB) and only delivers events for repositories where the app is installed.
- A valid HMAC signature plus the signed `installation.id` in the payload is the sole authorization needed to mint a short-lived GitHub App installation access token via an RS256 JWT (`POST /app/installations/{id}/access_tokens`).
- Installation tokens are cached in memory per installation until 5 minutes before expiry and are never logged.

### Shared open-review and bug-bank recording pipeline

Every accepted `pull_request` event (`opened`, `reopened`, `synchronize`, `ready_for_review`) enters a bounded worker pool (4 concurrent workers backed by a bounded pending queue of 32; webhook deliveries return `202` when queued and `503` only when the queue is full so GitHub can redeliver) and feeds the exact same pipeline as public open reviews:

1. Verify the pull request's current head SHA via GitHub PR metadata (`GET /repos/{owner}/{repo}/pulls/{number}`, `Accept: application/vnd.github+json`) using the installation token (with bounded retries up to 3 attempts and short backoff for transient 5xx/408/429/network errors across prep calls); if the head SHA has already moved beyond the delivered webhook SHA, log sanitized and stop so the newer delivery reviews the new head.
2. Check for an existing app-attributed success/no-content review comment marker (`<!-- veriforge-review:<owner/repo>#<pr>@<headSHA> -->`, using canonical lowercase `<owner/repo>`) across up to 50 pages of issue comments (100 per page, scanning newest pages down from `Link` `rel="last"` when present and logging honestly if capped) **before** fetching the diff or submitting a job, so redeliveries after job archival do not rerun deterministic jobs or mutate linked results. Terminal failure comments use a separate failure marker (`<!-- veriforge-review-failed:<owner/repo>#<pr>@<headSHA> -->`), so same-head retries after a failure still run and can post a success comment while repeated failures remain idempotent.
3. Fetch the pull request diff using the installation token (`Accept: application/vnd.github.diff`, capped at 8 MiB, UTF-8 validated) and re-verify the PR head SHA to close any race between metadata and diff fetches.
4. Reconstruct review input via `inputFromDiff` and assign the deterministic open-PR identity (`pull\x00<owner/repo>\x00<pr>\x00<headSHA>\x00<diffHash>` with canonical lowercase `<owner/repo>`), so reviews of the same PR head via `/review` and via the GitHub App deduplicate to a single job and recording. If the diff has no reviewable content (deletions only, binary files, or empty excerpts/diff), post one idempotent marker notice comment instead of exiting silently.
5. Submit through `openReviewService` (`openJobFor`, `validateReviewJob`, `SubmitOwnedDeterministicWithWaitPinSnapshot` under the `open` tenant) and record via `openReviewRecorder.recordSubmission(...)`.
6. For public repositories, the recording feeds the existing comparator comment fetch (CodeRabbit) -> missed-finding comparison -> adjudication queue (`GET /v1/missed-findings/queue`) -> production bug bank flow unchanged.
7. Wait for the terminal job state (up to a bounded 60-minute post-submission wait budget, separate from the 2-minute prep and comment-post budgets) and post one idempotent PR issue comment prefixed with `<!-- veriforge-review:<owner/repo>#<pr>@<headSHA> -->` on completion/no-content or `<!-- veriforge-review-failed:<owner/repo>#<pr>@<headSHA> -->` on terminal failure (re-checking right before posting). If `model_status` is `skipped`, `failed`, or unavailable with zero findings, the comment explicitly reports that no model verdict was produced rather than claiming `No issues found`.

### Private repositories and known limitations

- **Private repository comments:** When `repository.private` is `true`, automated review and PR commenting work via the installation token, and Veriforge omits the `[View full review](...)` public status link from the PR comment, noting that findings are shown only in the comment.
- **Recorded job ID reachability:** Because GitHub App reviews currently share the `openReviewService` orchestrator and `openReviewRecorder` pipeline, the underlying recorded job remains reachable by its unlinked `open-<hash>` ID on `GET /v1/open/reviews/{job_id}` (the `job_id` is derived from `pull\x00<owner/repo>\x00<pr>\x00<headSHA>\x00<diffHash>`, so it is not guessable without knowing the diff hash).
- **Public-only comparator collection:** For private repositories, review and comment posting work, while CodeRabbit comparator collection in `openReviewRecorder` is public-only today because it runs asynchronously on completion and retry without installation-token access (installation tokens are never stored on disk).

### Abuse controls and honest degradation

- **Loop prevention:** Draft pull requests (except `ready_for_review`) and bot senders (`sender.type == "Bot"` or login ending in `[bot]`) are skipped with `200`.
- **Rate limiting & deduplication:** Each installation is limited to `VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR` reviews per hour (default `20`; exceeded returns `429` with `Retry-After`). Duplicate deliveries for an already queued or running `<repo>#<pr>@<head>` return `200 {"status":"duplicate"}`. When all 4 workers and all 32 pending queue slots are full, new deliveries return `503 github_app_busy` and refund their rate-limit charge.
- **Comparator comment events:** `pull_request_review_comment` and `issue_comment` deliveries return `200` (`ignored`) because comparator comments are already collected by the review recording pipeline; this endpoint never writes the eval dataset directly.
- **Honest unconfigured behavior:** If no webhook secret is configured, every delivery returns `503 github_app_not_configured`. If the webhook secret is set but the App ID or RSA private key is missing or invalid, `ping` and `installation` events still return `200`, while `pull_request` deliveries return `503 github_app_not_configured` so failed deliveries remain visible and redeliverable in GitHub.

## Environment variables

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `VERIFORGE_GITHUB_APP_ID` | For PR reviews | *(empty)* | Numeric GitHub App ID used as the JWT `iss` claim |
| `VERIFORGE_GITHUB_APP_WEBHOOK_SECRET` | Yes | Falls back to `VERIFORGE_GITHUB_WEBHOOK_SECRET` | HMAC-SHA256 secret verifying `X-Hub-Signature-256` |
| `VERIFORGE_GITHUB_APP_PRIVATE_KEY_PATH` | One of PATH or B64 | *(empty)* | Path to the app's RSA private key PEM file (PKCS#1 or PKCS#8); preferred on host |
| `VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64` | One of PATH or B64 | *(empty)* | Single-line base64-encoded RSA private key PEM (convenient for Docker Compose) |
| `VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR` | No | `20` | Sliding-window hourly review limit per installation |
| `VERIFORGE_PUBLIC_BASE_URL` | No | `https://veriforge.sieralabs.com` | Base URL for full-review status links in PR comments |
| `VERIFORGE_GITHUB_APP_API_BASE` | No | `https://api.github.com` | GitHub API base URL (`https` only, or loopback `http` for local tests; no userinfo/query/fragment) |

## Owner setup steps (`sieralabs` org)

### 1. Create the GitHub App

1. Open the `sieralabs` organization settings:
   - Go to **Organization Settings -> Developer settings -> GitHub Apps -> New GitHub App**
   - Direct URL: `https://github.com/organizations/sieralabs/settings/apps/new`
2. Fill in **Basic information**:
   - **GitHub App name:** `Veriforge` (or `Veriforge Code Review` if taken)
   - **Homepage URL:** `https://veriforge.sieralabs.com`
3. Configure **Webhook**:
   - Check **Active**
   - **Webhook URL:** `https://veriforge.sieralabs.com/v1/webhooks/github-app`
   - **Webhook secret:** generate a strong random secret (for example, `openssl rand -hex 32`) and save it for step 2
4. Configure **Repository permissions**:
   - **Pull requests:** `Read and write`
   - **Issues:** `Read and write` *(required for posting PR issue comments)*
   - **Contents:** `Read-only`
   - **Metadata:** `Read-only` *(mandatory)*
5. Under **Subscribe to events**, check:
   - **Pull request**
6. Under **Where can this GitHub App be installed?**, select:
   - **Any account** *(allows external users and organizations to install the app)*
7. Click **Create GitHub App**.
8. On the app's General page:
   - Copy the numeric **App ID**.
   - Scroll to **Private keys** and click **Generate a private key** to download the `.pem` file.

### App manifest reference

If creating the app via GitHub's App Manifest flow, use settings equivalent to:

```json
{
  "name": "Veriforge",
  "url": "https://veriforge.sieralabs.com",
  "hook_attributes": {
    "url": "https://veriforge.sieralabs.com/v1/webhooks/github-app",
    "active": true
  },
  "public": true,
  "default_permissions": {
    "pull_requests": "write",
    "issues": "write",
    "contents": "read",
    "metadata": "read"
  },
  "default_events": [
    "pull_request"
  ]
}
```

### 2. Configure the staging droplet `.env`

Base64-encode the downloaded `.pem` private key onto one line:

```bash
# Linux
base64 -w 0 /path/to/veriforge.private-key.pem

# macOS
base64 -i /path/to/veriforge.private-key.pem | tr -d '\n'
```

Add the three required values to the droplet's `.env` file (mode `0600`, never committed to git):

```dotenv
VERIFORGE_GITHUB_APP_ID=<numeric-app-id>
VERIFORGE_GITHUB_APP_WEBHOOK_SECRET=<generated-webhook-secret>
VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64=<single-line-base64-pem>
```

Optional overrides (defaults shown):

```dotenv
VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR=20
VERIFORGE_PUBLIC_BASE_URL=https://veriforge.sieralabs.com
```

### 3. Redeploy `platform` and `dashboard`

On the staging droplet in the repository checkout, rebuild and restart the `platform` and `dashboard` containers so nginx picks up `location = /v1/webhooks/github-app` and `platform` picks up the new environment variables:

```bash
docker compose -f docker-compose.staging.yml -f docker-compose.public.yml up -d --build platform dashboard
```

(If running loopback-only without the public Traefik overlay, omit `-f docker-compose.public.yml`.)

Verify the container health, then open **App Settings -> Advanced -> Recent Deliveries**, redeliver the initial `ping` webhook (which may have failed before deploy), and confirm it returns `200 {"status":"pong"}`.

### 4. Smoke test on a repository

1. Install the app on a test repository (from the app's **Install App** tab).
2. Open a non-draft pull request from a human GitHub account (not a bot) with at least one modified code file.
3. Confirm the delivery in **Recent Deliveries** returned `202 {"status":"accepted",...}`.
4. Once analysis finishes, expect a single PR comment containing:
   - First line marker: `<!-- veriforge-review:<owner/repo>#<pr>@<headSHA> -->`
   - Heading `## Veriforge Review`
   - Findings (`[SEVERITY]`, `` `file:line` ``, title, truncated evidence; up to 20 listed plus an honest remainder count), an explicit `No issues found in the reviewed diff.` line (only when `model_status` is `reviewed`), or a no-model-verdict / no-reviewable-content notice
   - Truncation/coverage notes if the diff was truncated or partial
   - For public repositories, a `[View full review](https://veriforge.sieralabs.com/v1/open/reviews/<job_id>)` link (omitted for private repositories)
5. Redeliver the same `pull_request` webhook from **Recent Deliveries** and confirm no duplicate comment is posted.
6. Check that the review flowed into the missed-findings queue (using a configured bearer token with `review_read` scope on the `open` tenant, plus either `job_id` or canonical lowercase `repository` + `pull_request`):

```bash
# By job ID (from the PR comment's /v1/open/reviews/<job_id> link):
curl -fsS \
  -H "Authorization: Bearer <review-read-token>" \
  -H "X-Veriforge-Tenant: open" \
  "https://veriforge.sieralabs.com/v1/missed-findings/queue?job_id=<open-job-id>"

# Or by canonical lowercase repository and pull request number:
curl -fsS \
  -H "Authorization: Bearer <review-read-token>" \
  -H "X-Veriforge-Tenant: open" \
  "https://veriforge.sieralabs.com/v1/missed-findings/queue?repository=<owner/repo>&pull_request=<pr-number>"
```

### 5. Operator redelivery procedure (`503` busy / `429` rate-limited)

When traffic spikes or an installation hits its hourly cap, Veriforge returns `503 github_app_busy` (pending queue full; quota charge refunded) or `429 rate_limit_exceeded` (with a `Retry-After` header in seconds) so GitHub marks the delivery as failed and keeps it redeliverable:

1. Open **GitHub App Settings -> Advanced -> Recent Deliveries** and inspect failed `pull_request` deliveries (`503` or `429`).
2. For `503 github_app_busy`, wait for active reviews to drain (check `platform` container logs) and click **Redeliver** on the latest `pull_request` delivery for each affected PR.
3. For `429 rate_limit_exceeded`, wait at least the `Retry-After` seconds reported in the delivery response before clicking **Redeliver** (or raise `VERIFORGE_GITHUB_APP_MAX_REVIEWS_PER_HOUR` and redeploy `platform` if sustained legitimate volume requires a higher cap).
4. If newer commits were pushed before redelivery, redeliver only the latest `pull_request` delivery per PR; any redelivered stale-SHA webhook is skipped automatically once Veriforge checks current PR metadata. If a review previously failed terminally and posted `<!-- veriforge-review-failed:... -->`, redelivering the same head SHA reruns the review and posts the success comment once completed.
