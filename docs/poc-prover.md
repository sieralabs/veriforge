# PoC Prover (Isolated E2B Sandbox)

The PoC prover takes a finding from a completed codebase audit
(`POST /v1/audits`), generates a bounded proof-of-concept harness, and executes
it **exclusively inside an ephemeral E2B cloud sandbox** via the existing
`services/sandbox-runner` Unix-socket broker.

Untrusted PoC code is **never** executed on the host droplet or inside the
`platform-go` container.

## Security & Isolation Guarantees

- **E2B-only execution**: Every proof runs in a fresh per-run E2B cloud sandbox
  created with `allow_internet_access=False`, preventing any network access to
  production Veriforge, the host droplet, or external services. The sandbox is
  destroyed in a `finally:` block after each run.
- **Fail-closed availability**: When `VERIFORGE_CODING_SANDBOX_SOCKET` is unset,
  `E2B_API_KEY` is missing, or the E2B broker returns an error, the endpoint
  returns HTTP `503 Service Unavailable` with `verdict: "unproven"`. It never
  falls back to local execution.
- **Resource & output caps**: Enforced by `services/sandbox-runner` (`10s`
  command timeout, `64 KiB` per-stream output cap, `1 MiB` streamed abort+kill
  ceiling, `50` files / `100k` chars per file / `400k` chars total, `2`
  concurrent runs) plus response truncation (`16 KiB` per stream) and secret
  redaction on all outputs, scripts, and logs.
- **No faked proofs**: A finding receives `verdict: "proven"` **only** when the
  sandbox exits with status `0`, does not time out, and prints the exact
  per-run random canary (`VERIFORGE_POC_VERDICT:PROVEN:<canary>`). Blocked
  targets return `verdict: "unproven"`; timeouts, missing markers, crashes, or
  unsupported runtimes return `verdict: "inconclusive"`.

## Endpoint & Contracts

- Request schema: [`contracts/poc-prove-request.schema.json`](../contracts/poc-prove-request.schema.json)
- Response schema: [`contracts/poc-prove-result.schema.json`](../contracts/poc-prove-result.schema.json)

### `POST /v1/audits/{job_id}/prove` (Authenticated)

Requires the same authentication and job-ownership check as
`GET /v1/audits/{job_id}` (personal `vf_live_` API key, platform bearer token
with `audit_read`, or dashboard session cookie with CSRF).

```json
{
  "finding_id": "audf-0123456789abcdef"
}
```

Or select by 0-based index into the audit's ranked findings (`finding_index`),
with optional `files` override (strictly validated against path traversal and
secret-filename rules) and optional `language` (`"auto"`, `"python"`, or
`"node"`).

### Response fields

- `verdict`: `"proven" | "unproven" | "inconclusive"`
- `verdict_reason`: plain-language explanation of the sandbox outcome
- `sandbox`: `runtime: "e2b"`, `language`, `entrypoint`, `internet_access: false`,
  `exit_code`, `timed_out`, `truncated`, `duration_ms`
- `evidence`: truncated, secret-redacted `stdout` and `stderr`, `marker_matched`,
  and SHA-256 `evidence_hash`
- `poc`: `generator`, `execution_mode`, `entrypoint`, secret-redacted `script`,
  and SHA-256 `script_hash`

## Configuration

| Environment variable | Default | Purpose |
| --- | --- | --- |
| `VERIFORGE_CODING_SANDBOX_SOCKET` | unset (Compose sets `/run/veriforge-sandbox/runner.sock`) | Unix socket path to `services/sandbox-runner` |
| `VERIFORGE_POC_RATE_LIMIT` | `30` | Authenticated PoC prove runs per window |
| `VERIFORGE_POC_RATE_WINDOW` | `1h` | Sliding window for PoC prover rate limit |

## Honest Limitations

- The default E2B sandbox image provides Python (`python3`) and Node (`node`)
  without a PHP binary. Python and Node findings execute directly against the
  staged target module inside E2B (`python_e2b_harness` / `node_e2b_harness`).
  WordPress/PHP findings run a semantic WordPress request/SQLite harness inside
  E2B (`php_wp_e2b_harness`) that parses the staged PHP file, verifies whether
  access-control/sanitization guards block an unauthenticated request, and
  reproduces the sink condition; findings whose runtime or vulnerability class
  cannot be proven automatically return `inconclusive`.
