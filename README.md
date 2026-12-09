# Veriforge

Autonomous engineering intelligence: **verify, fix, ship**.

Veriforge is an independent, multi-service platform for evidence-based code review, secure validation, and automated remediation. It is designed to move beyond AI-generated comments: every finding should be tied to a commit, supported by evidence, validated against the repository, and reproducible by another engineer or agent.

## Vision

Veriforge is being built as an autonomous engineering control plane. Its long-term loop is:

```text
Pull request
    ↓
Repository reconnaissance
    ↓
Parallel review, build, test, and security analysis
    ↓
Finding normalization and evidence collection
    ↓
Fix proposal and patch validation
    ↓
Regression testing and reviewer verification
    ↓
Provenance report and merge decision
```

The goal is not merely to find issues, but to explain **what** was found, **where** it was found, **why** it matters, **which commit** was analyzed, and **what test** proves that a fix is valid.

## Initial architecture

- `services/platform-go` — Go API and orchestrator; owns review jobs, lifecycle, idempotency, service boundaries, and final finding publication.
- `services/security-rust` — Rust security gateway; owns request validation, token lifecycle, audit events, rate limiting, and the security boundary for repository operations.
- `services/ai-python` — Python analysis and review pipeline; owns provider adapters, retry/fallback behavior, structured errors, redaction, and finding synthesis.
- `apps/dashboard` — TypeScript operator interface for lifecycle, findings, provenance, and review status.
- `contracts` — versioned JSON contracts shared by every service.

Each language has a focused role rather than forcing the whole platform into one runtime:

| Layer | Responsibility | Why it fits |
| --- | --- | --- |
| Go | Platform orchestration and job lifecycle | Efficient concurrency and clear service boundaries |
| Rust | Security gateway and validation | Memory safety and strong control over sensitive operations |
| Python | AI/review pipeline | Fast iteration across models, providers, and analysis strategies |
| TypeScript | Dashboard and operator experience | Strong typing for interactive workflows and provenance views |

Veriforge is built independently from scratch. External reviewers may be used to improve quality, but no external code-review engine is imported, embedded, wrapped, invoked, or used as a runtime dependency.

## Reproducible execution

Builds and tests can run in dedicated Veriforge sandboxes with the required Go, Rust, Python, Node/npm, and security-audit toolchains. Agents use separate sandboxes so parallel work does not contend for dependencies, ports, processes, or working trees.

The intended agent workflow is:

1. Create an isolated branch/worktree and a dedicated sandbox.
2. Implement only the assigned scope.
3. Run formatting, tests, builds, race checks, and security audits in the Veriforge sandbox.
4. Record the exact commit, sandbox, commands, and results.
5. Open a pull request and wait for independent review.
6. Verify every reviewer finding against the current code; fix valid bugs and record stale, duplicate, invalid, or accepted-risk findings.
7. Re-run validation on the final head before merge.

This keeps “works on my machine” from becoming the definition of correctness and makes results easier to reproduce.

## Staging Docker deployment

The repository includes a staging-oriented Compose bundle. It builds all four services, keeps the Go, Python, and Rust listeners on the internal Compose network, and publishes only the dashboard on loopback (`127.0.0.1:8088` by default). The Rust gateway keeps its local loopback default outside Docker; Compose sets `VERIFORGE_SECURITY_HOST=0.0.0.0` so its healthcheck and internal callers can reach it without publishing the port.

```bash
cp .env.example .env
${EDITOR:-vi} .env                         # set required credentials out-of-band
 # Safe topology check: do not render populated secret values.
 docker compose --env-file .env -f docker-compose.staging.yml config --no-interpolate
 docker compose --env-file .env -f docker-compose.staging.yml up -d --build
 dashboard_endpoint=$(docker compose --env-file .env -f docker-compose.staging.yml port dashboard 8080)
 curl --fail "http://${dashboard_endpoint}/healthz"
docker compose --env-file .env -f docker-compose.staging.yml ps
```

`VERIFORGE_SECURITY_TOKEN` and `VERIFORGE_PLATFORM_AUTH_IDENTITIES` are intentionally required by Compose and have no committed defaults. The platform value is a JSON array such as `[{"token":"replace-with-a-secret","id":"staging-user","tenant_id":"staging-tenant","repository":"org/repo","role":"owner"}]`; use a generated token in a real deployment. `VERIFORGE_SECURITY_ADMIN_TOKEN` is optional; unset or empty disables administrative endpoints. Plain `docker compose config` renders resolved secrets, so use `config --no-interpolate` for a safe topology check. Do not commit `.env`, put credentials in image layers, or expose backend ports through a host mapping. Put TLS/authentication and any external reverse proxy in front of the dashboard before making staging reachable beyond the local host. Stop the stack with `docker compose --env-file .env -f docker-compose.staging.yml down`.

## Local development

The Rust quickstart stores a reusable bearer token under the user-owned state directory and sends it to `127.0.0.1:8091`. Use this workflow only on a machine where untrusted local processes cannot bind or intercept that port; the client does not authenticate the loopback listener before sending the token. Stop the gateway before deleting or rotating the token, because removing the file does not revoke a token already loaded by a running process.

```bash
# Go API
cd services/platform-go
export VERIFORGE_PLATFORM_AUTH_MODE=enforced
export VERIFORGE_PLATFORM_AUTH_IDENTITIES='[{"token":"replace-with-a-secret","id":"local-user","tenant_id":"local-tenant","repository":"org/repo","role":"owner"}]'
export VERIFORGE_AI_ANALYZE_URL='http://127.0.0.1:8090/v1/analyze'
go run .

# Python AI service
cd services/ai-python && python3 server.py

# Rust security gateway
(
cd services/security-rust
case "${XDG_STATE_HOME:-}" in /*) state_root="$XDG_STATE_HOME";; *) state_root="$HOME/.local/state";; esac
token_dir="$state_root/veriforge"
token_file="$token_dir/security-token"
original_umask=$(umask)
umask 077
mkdir -p "$state_root"
lock_path="$state_root/veriforge.start.lock"
if ! command -v flock >/dev/null 2>&1; then
  printf '%s\n' 'flock is required for serialized gateway startup and token rotation' >&2
  exit 1
fi
if [ -L "$lock_path" ]; then
  printf '%s\n' 'refusing a symlinked startup lock' >&2
  exit 1
fi
if [ ! -e "$lock_path" ]; then
  (umask 077; set -o noclobber; : >"$lock_path") 2>/dev/null || true
fi
if [ -L "$lock_path" ] || ! exec 9<>"$lock_path"; then
  printf '%s\n' 'cannot open the startup lock safely' >&2
  exit 1
fi
if ! python3 - <<'PY'
import os
import stat

lock_stat = os.fstat(9)
if (not stat.S_ISREG(lock_stat.st_mode) or lock_stat.st_uid != os.getuid() or
        stat.S_IMODE(lock_stat.st_mode) != 0o600):
    raise SystemExit('refusing an unsafe startup lock')
PY
then
  exit 1
fi
if ! flock -n 9; then
  printf '%s\n' 'another gateway startup or token rotation is already in progress' >&2
  exit 1
fi
health_status=$(curl -q --noproxy 127.0.0.1 --connect-timeout 1 --max-time 2 -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:8091/healthz || true)
if [ "$health_status" = 200 ] || [ "$health_status" = 429 ]; then
  printf '%s\n' 'gateway is already running; stop it before initializing or rotating its token' >&2
  exit 1
fi
if [ -L "$token_dir" ]; then
  printf '%s\n' 'refusing a symlinked token directory' >&2
  exit 1
fi
token_dir_created=0
if [ -L "$token_dir" ]; then
  printf '%s\n' 'refusing a symlinked token directory' >&2
  exit 1
elif [ -e "$token_dir" ]; then
  if [ ! -d "$token_dir" ] || [ ! -O "$token_dir" ]; then
    printf '%s\n' 'refusing an unowned or inaccessible token directory' >&2
    exit 1
  fi
else
  if ! mkdir "$token_dir"; then
    printf '%s\n' 'cannot create the token directory' >&2
    exit 1
  fi
  token_dir_created=1
fi
protect_token_dir() {
  TOKEN_DIR="$1" python3 - <<'PY'
import os
import stat

directory = os.environ["TOKEN_DIR"]
dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
try:
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid():
        raise SystemExit("refusing an unowned token directory")
    os.fchmod(dir_fd, 0o700)
finally:
    os.close(dir_fd)
PY
}
if [ "$token_dir_created" -eq 1 ]; then
  if ! protect_token_dir "$token_dir"; then
    printf '%s\n' 'cannot protect the token directory' >&2
    exit 1
  fi
else
  if ! TOKEN_DIR="$token_dir" python3 - <<'PY'
import os
import stat

directory = os.environ["TOKEN_DIR"]
directory_stat = os.stat(directory, follow_symlinks=False)
if (not stat.S_ISDIR(directory_stat.st_mode) or directory_stat.st_uid != os.getuid() or
        stat.S_IMODE(directory_stat.st_mode) != 0o700):
    raise SystemExit("refusing an unsafe existing token directory")
PY
  then
    exit 1
  fi
fi
load_token() {
  TOKEN_DIR="$1" TOKEN_NAME="$2" python3 - <<'PY'
import os
import stat
import sys

directory = os.environ["TOKEN_DIR"]
name = os.environ["TOKEN_NAME"]
dir_fd = file_fd = None
try:
    dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid() or stat.S_IMODE(directory_stat.st_mode) != 0o700:
        raise SystemExit("refusing an unsafe token directory")
    file_fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=dir_fd)
    file_stat = os.fstat(file_fd)
    if (not stat.S_ISREG(file_stat.st_mode) or file_stat.st_uid != os.getuid() or
            stat.S_IMODE(file_stat.st_mode) != 0o600):
        raise SystemExit("refusing an unsafe token file")
    token = os.read(file_fd, 514)
    if token.endswith(b"\n"):
        token = token[:-1]
finally:
    if file_fd is not None:
        os.close(file_fd)
    if dir_fd is not None:
        os.close(dir_fd)
if not 1 <= len(token) <= 512 or any(not 33 <= byte <= 126 for byte in token):
    raise SystemExit("token file contains invalid token characters")
sys.stdout.buffer.write(token)
PY
}

create_token() {
  TOKEN_DIR="$1" TOKEN_VALUE="$2" python3 - <<'PY'
import os
import secrets
import stat

directory = os.environ["TOKEN_DIR"]
token = os.environ["TOKEN_VALUE"].encode("ascii")
if not 1 <= len(token) <= 512 or any(not 33 <= byte <= 126 for byte in token):
    raise SystemExit("generated token is invalid")
dir_fd = file_fd = None
temporary_name = None
try:
    dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid() or stat.S_IMODE(directory_stat.st_mode) != 0o700:
        raise SystemExit("refusing an unsafe token directory")
    for _ in range(10):
        candidate = ".security-token." + secrets.token_hex(8)
        try:
            file_fd = os.open(candidate, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=dir_fd)
            temporary_name = candidate
            break
        except FileExistsError:
            continue
    if file_fd is None:
        raise SystemExit("cannot create a unique temporary token file")
    remaining = memoryview(token)
    while remaining:
        remaining = remaining[os.write(file_fd, remaining):]
    os.fsync(file_fd)
    os.close(file_fd)
    file_fd = None
    os.link(temporary_name, "security-token", src_dir_fd=dir_fd, dst_dir_fd=dir_fd, follow_symlinks=False)
    os.fsync(dir_fd)
    os.unlink(temporary_name, dir_fd=dir_fd)
    temporary_name = None
    os.fsync(dir_fd)
except Exception as exc:
    if temporary_name is not None:
        try:
            os.unlink(temporary_name, dir_fd=dir_fd)
        except OSError:
            pass
    raise SystemExit(f"cannot create token safely: {exc}")
finally:
    if file_fd is not None:
        os.close(file_fd)
    if dir_fd is not None:
        os.close(dir_fd)
PY
}

# Stop the gateway before deleting or rotating the token: removing the file
# cannot revoke a token already loaded by a running or starting process.
if [ -e "$token_file" ] || [ -L "$token_file" ]; then
  if ! token="$(load_token "$token_dir" security-token)"; then
    printf '%s\n' 'refusing an unsafe or invalid existing token; remove it only for intentional rotation' >&2
    exit 1
  fi
else
  token="$(openssl rand -hex 32)" || {
    printf '%s\n' 'cannot generate a token' >&2
    exit 1
  }
  if ! create_token "$token_dir" "$token"; then
    printf '%s\n' 'cannot create or protect the token' >&2
    exit 1
  fi
fi
export VERIFORGE_SECURITY_TOKEN="$token" # use a secret-store injection in production
umask "$original_umask"
cargo run
)

# In a second terminal, load the same local token file and validate a command
(
# Use the same HOME and XDG_STATE_HOME values as the server terminal.
# If XDG_STATE_HOME was unset there, leave it unset here too.
case "${XDG_STATE_HOME:-}" in /*) state_root="$XDG_STATE_HOME";; *) state_root="$HOME/.local/state";; esac
token_dir="$state_root/veriforge"
token_file="$token_dir/security-token"
load_token() {
  TOKEN_DIR="$1" TOKEN_NAME="$2" python3 - <<'PY'
import os
import stat
import sys

directory = os.environ["TOKEN_DIR"]
name = os.environ["TOKEN_NAME"]
dir_fd = file_fd = None
try:
    dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid() or stat.S_IMODE(directory_stat.st_mode) != 0o700:
        raise SystemExit("refusing an unsafe token directory")
    file_fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=dir_fd)
    file_stat = os.fstat(file_fd)
    if (not stat.S_ISREG(file_stat.st_mode) or file_stat.st_uid != os.getuid() or
            stat.S_IMODE(file_stat.st_mode) != 0o600):
        raise SystemExit("refusing an unsafe token file")
    token = os.read(file_fd, 514)
    if token.endswith(b"\n"):
        token = token[:-1]
finally:
    if file_fd is not None:
        os.close(file_fd)
    if dir_fd is not None:
        os.close(dir_fd)
if not 1 <= len(token) <= 512 or any(not 33 <= byte <= 126 for byte in token):
    raise SystemExit("token file contains invalid token characters")
sys.stdout.buffer.write(token)
PY
}
if ! token="$(load_token "$token_dir" security-token)"; then
  printf '%s\n' 'refusing an unsafe or missing token file' >&2
  exit 1
fi
export VERIFORGE_SECURITY_TOKEN="$token"
python3 - <<'PY' | curl -q --config -
import os

token = os.environ["VERIFORGE_SECURITY_TOKEN"]
if not (1 <= len(token) <= 512) or any(not 33 <= ord(char) <= 126 for char in token):
    raise SystemExit("token file contains invalid token characters")
token = token.replace("\\", "\\\\").replace('"', '\\"')
print('url = "http://127.0.0.1:8091/v1/validate"')
print('noproxy = "127.0.0.1"')
print(f'header = "Authorization: Bearer {token}"')
print('header = "Content-Type: application/json"')
print('data = "{\\"command\\":\\"git diff --check\\"}"')
PY
)

# Dashboard
cd apps/dashboard && npm install && npm run dev
```

Authenticated review requests must include `Authorization: Bearer replace-with-a-secret` and `X-Veriforge-Tenant: local-tenant`; the platform intentionally refuses to start without explicit identity configuration. The default ports are `8080` (Go), `8090` (Python), `8091` (Rust), and `5173` (dashboard).

## Design rules

1. Services communicate through versioned contracts, not shared implementation details.
2. Only the Go platform creates review jobs and publishes final findings.
3. Python may propose findings; the Rust gateway must validate repository commands.
4. Repository code is untrusted input and must never receive platform secrets.
5. Every service exposes `/healthz` and returns structured JSON errors.
6. Findings, file paths, and reviewer text are untrusted data and must be verified against the actual repository.
7. Every automated decision should retain enough provenance to explain its input, evidence, and validation result.
8. Resource usage must be bounded with explicit timeouts, quotas, concurrency limits, and cleanup behavior.

### Review job lifecycle API

`POST /v1/reviews` accepts a review job and returns `202 Accepted` with the
queued `review-result` representation. A request with an `Idempotency-Key` can
be replayed safely: the same key and payload return the existing result, while
a different payload returns `409 Conflict`. A request without a key is still
stored, so if its `202` response is lost, callers can reconcile it with
`GET /v1/reviews/{job_id}`. The lookup returns the current `review-result` or a
structured `404` when the job is unknown; it does not mutate or enqueue work.

The platform enforces tenant ownership for submit, status, and cancel operations;
authorization also binds the principal to the repository. Job and idempotency
keys are tenant-scoped, so another tenant receives a denial rather than
observing or replaying the existing job. Native GitHub webhooks require a
configured tenant/repository identity, verify the HMAC signature, and use the
event plus SHA-256 body digest for replay semantics. When trusted-relay
freshness is enabled, every request must include a timestamp within the
configured skew window.

Without durable lifecycle state, the process-local store retains each job for
30 minutes after its last lifecycle update and is capped at 10,000 entries.
Expiry is cleaned during store operations. At the cap, only the oldest terminal
job (completed, cancelled, or failed beyond its retry budget) is evicted for a
new admission; active and retryable jobs are protected, and a store containing
only active work returns `409 Conflict` with `lifecycle_capacity_exceeded`.
Expiry or eviction also removes the associated idempotency and tenant-ownership
records.

For durable lifecycle state, set `VERIFORGE_PLATFORM_STATE_PATH` to a private
JSON snapshot path. `VERIFORGE_PLATFORM_MAX_JOBS` bounds retained records
(default `1000`) and `VERIFORGE_PLATFORM_RETENTION` controls cleanup of
completed or cancelled records (for example `24h`; unset or `0` disables
retention cleanup). Writes use a `0600` temporary file, file and directory
sync, and atomic replacement. Running jobs are re-queued on restart and
generation tokens reject stale workers; failures after replacement are reported
as uncertain so callers do not incorrectly assume an in-memory rollback.

## Development principles

Veriforge is delivered through focused pull requests. A green CI result is necessary but not sufficient: changes also require relevant evidence, regression coverage, and review provenance. CodeRabbit, Devin, and other reviewers provide independent signals; their findings are never applied blindly and do not replace verification against the code and tests.

The project prioritizes a reliable foundation before more autonomous behavior: stable contracts, deterministic finding handling, secure boundaries, bounded resources, observable workflows, and reproducible integration tests.
