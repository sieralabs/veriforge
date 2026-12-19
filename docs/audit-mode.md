# Full Codebase Audit Mode

Full codebase audit mode scans an entire repository or plugin bundle rather
than a pull-request diff. It pairs a deterministic attack-surface map with
Veriforge's existing citation-verified review pipeline, production Bug Patterns
Bank and Security Patterns Bank hints, and exposure-weighted risk ranking.

## Pipeline

1. **Input validation & safety**:
   - Authenticated-only (`POST /v1/audits`, `GET /v1/audits/{job_id}`).
   - Strict path-traversal rejection: rejects absolute paths, backslashes,
     `./` prefixes, `.` / `..` segments, percent-encoded traversal
     (`%2e`, `%2f`, `%5c`, `%00`), control/NUL characters, duplicate paths, and
     file/directory prefix collisions.
   - Body cap: `8 MiB`, up to `500` validated files per submitted bundle.
   - Review-pipeline admission caps: `50` files, `2,000,000` characters, and
     `20` chunks. Files with higher-exposure entry points are prioritized first;
     any dropped or clipped files are reported via explicit `truncation`
     metadata (`truncation.partial: true`) and a leading truncation warning in
     `warnings`.
   - Secret redaction is applied to all surface snippets, finding titles,
     evidence quotes, warnings, and logs, as well as to excerpts forwarded to
     the AI service.
2. **Deterministic surface map**:
   - **WordPress / PHP**: maps `wp_ajax_` and `wp_ajax_nopriv_` handlers,
     `register_rest_route` endpoints (including `permission_callback` inspection
     for `__return_true`, missing callbacks, or capability/auth checks),
     `admin_post_` and `admin_post_nopriv_` handlers, `add_shortcode` tags,
     capability checks (`current_user_can`, `user_can`, `is_super_admin`),
     nonce checks (`wp_verify_nonce`, `check_ajax_referer`,
     `check_admin_referer`), auth flows (`wp_authenticate`, `wp_signon`,
     `wp_set_auth_cookie`, `is_user_logged_in`), and `is_admin()` misuse without
     capability checks.
   - **Go, TypeScript, JavaScript, Python, Rust**: maps HTTP routes/handlers
     (`HandleFunc`/`Handle`/router methods, Express/Fastify/Hono/Next.js routes,
     Flask/FastAPI/Django routes, Actix/Axum/Rocket routes) and surrounding
     authentication/authorization guards.
3. **Review pipeline + pattern bank hints**:
   - Reuses the existing durable `Orchestrator`, review worker, AI `/v1/analyze`
     pipeline (`mode: "security"` with the surface map in `diff_context`), and
     deterministic citation verification.
   - Retrieves production hints from the Bug Patterns Bank (including
     cross-language `security`-category patterns when auditing ecosystems like
     PHP/WordPress) and any optional operator-mounted production Security
     Patterns Bank directory (`VERIFORGE_SECBANK_PRODUCTION_DIR`).
   - Enforces a hard cap of **at most 5 pattern hint IDs per finding** and
     reports live aggregate bank counts in `bank_context` (never hardcoded).
   - Held-out and measurement banks are never injected, embedded, or touched.
4. **Risk ranking (`severity x exposure`)**:
   - Severity weights: `critical=5`, `high=4`, `medium=3`, `low=2`, `info=1`.
   - Exposure weights: `unauthenticated=3`, `authenticated=2`, `admin=1`,
     `unknown=1`.
   - `risk_score = severity_weight * exposure_weight` (`1..15`), sorted
     deterministically by `risk_score` descending, then exposure descending
     (`unauthenticated > authenticated > admin`), then severity descending,
     then `file`, `line`, `title`.

## Authentication & Quotas

`POST /v1/audits` and `GET /v1/audits/{job_id}` are **authenticated-only**
(unauthenticated requests return `401 Unauthorized`):

1. **Personal API key**: `Authorization: Bearer vf_live_...` (`review` scope).
   Shares the account's monthly plan quota and per-actor rate limit.
2. **Platform bearer token**: `Authorization: Bearer <token>` (optional
   `X-Veriforge-Tenant` header matching the token's tenant). Enforces
   repository and role authorization (`audit_submit` for
   `owner`/`operator`/`service`; `audit_read` for any valid role) and tenant
   quota reservation matching `POST /v1/reviews`.
3. **Dashboard session cookie**: `veriforge_session` (same-origin CSRF enforced
   on `POST`).

Every `GET /v1/audits/{job_id}` verifies ownership: cross-tenant and cross-user
reads return `404 job_not_found`.

## Endpoints & Contracts

- Request schema: [`contracts/audit-request.schema.json`](../contracts/audit-request.schema.json)
- Response schema: [`contracts/audit-result.schema.json`](../contracts/audit-result.schema.json)

### `POST /v1/audits`

```json
{
  "repository": "wordpress/sample-plugin",
  "ref": "1.0.0",
  "ecosystem": "wordpress",
  "files": [
    {
      "path": "sample-plugin.php",
      "content": "<?php\nadd_action('wp_ajax_nopriv_export', 'sample_export');\n"
    }
  ],
  "wait": true,
  "wait_seconds": 300
}
```

Returns `200 OK` when the audit completes within the wait window or
`202 Accepted` with `Location: /v1/audits/<job_id>` when queued/running
(requests through the public Cloudflare ingress always return `202` immediately
for polling).

### `GET /v1/audits/{job_id}`

Returns the current `AuditResult` with `surface_map`, risk-ranked `findings`
(each carrying `finding_id`, `rank`, `risk_score`, `severity`, `exposure`,
`file`, `line`, `category`, `evidence`, `evidence_ref`, `pattern_hint_ids`),
`truncation`, `warnings`, `bank_context`, and `rate_limit`.

## Configuration

| Environment variable | Default | Purpose |
| --- | --- | --- |
| `VERIFORGE_AUDIT_RATE_LIMIT` | `60` | Authenticated audit submissions per window |
| `VERIFORGE_AUDIT_RATE_WINDOW` | `1h` | Audit rate-limit sliding window |
| `VERIFORGE_AUDIT_STORE_DIR` | `<VERIFORGE_EVAL_DATASET_DIR>/audits` | Durable `0600` JSON store for audit records |
| `VERIFORGE_SECBANK_PRODUCTION_DIR` | unset | Optional operator-mounted production security-bank directory |

## Honest Limitations

- Deterministic surface mapping uses lexical/line-level analysis and heuristic
  function-body indexing; dynamic hook names built at runtime (e.g.
  `add_action("wp_ajax_" . $dynamic, ...)`) or multi-hop indirect dispatch may
  require the AI review pass to classify exposure accurately.
- Bundles larger than 50 files, 2,000,000 characters, or 20 chunks are
  partially reviewed by the AI pipeline even though the deterministic surface
  map covers up to 500 validated files; inspect `truncation.partial` and
  `truncation.dropped_files` before treating a clean result as complete.
- Public Veriforge does not embed the private Security Patterns Bank contents;
  `bank_context.security_bank_total` reports the live HMAC-verified aggregate
  count, while pattern hint injection uses the production Bug Patterns Bank
  (including its security category) plus any operator-mounted
  `VERIFORGE_SECBANK_PRODUCTION_DIR`.
