#!/usr/bin/env bash
# One-command local self-host for Veriforge.
#
# Generates the two required secrets (platform auth identity and
# security-gateway token) into a git-ignored, mode-0600 env file, creates a
# local data directory for durable state, then builds and starts the Compose
# stack on loopback and waits for the dashboard health check. Generated
# secrets are never printed. Re-running reuses the existing env file.
#
# Usage:
#   ./scripts/self-host.sh            # start (or update) the stack
#   ./scripts/self-host.sh --down     # stop the stack, keep data and env
#   ./scripts/self-host.sh --dry-run  # prepare env/data, print the command
#
# Optional environment, read only when the env file is first created:
#   DASHBOARD_PORT              loopback port (default 8088)
#   VERIFORGE_AI_MODEL_API_KEY  model key; without it reviews are "skipped"
#   E2B_API_KEY                 sandbox key; without it runs return 503
#   VERIFORGE_SELFHOST_ENV_FILE env file path (default ./.env.selfhost)
#   VERIFORGE_SELFHOST_DATA_DIR data directory (default ./.veriforge-data)
set -euo pipefail
umask 077

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${VERIFORGE_SELFHOST_ENV_FILE:-$ROOT_DIR/.env.selfhost}"
DATA_DIR="${VERIFORGE_SELFHOST_DATA_DIR:-$ROOT_DIR/.veriforge-data}"
# Normalize to an absolute path: mkdir resolves relative paths against the
# invoking directory, while Compose resolves relative bind paths against
# its project directory (and a bare name becomes a named volume), so a
# relative override could mount a different directory than the one created.
case "$DATA_DIR" in
  /*) ;;
  *) DATA_DIR="$PWD/$DATA_DIR" ;;
esac
PORT="${DASHBOARD_PORT:-8088}"
MODE="up"

case "${1:-}" in
  "") ;;
  --down) MODE="down" ;;
  --dry-run) MODE="dry-run" ;;
  -h|--help)
    sed -n '2,20p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  *)
    echo "usage: $0 [--down|--dry-run]" >&2
    exit 2
    ;;
esac
if [ "$#" -gt 1 ]; then
  echo "usage: $0 [--down|--dry-run]" >&2
  exit 2
fi

# The port and paths land in a Compose env file; reject anything that could
# break out of its line or value.
case "$PORT" in
  ''|*[!0-9]*)
    echo "DASHBOARD_PORT must be a number between 1 and 65535" >&2
    exit 2
    ;;
esac
if [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  echo "DASHBOARD_PORT must be between 1 and 65535" >&2
  exit 2
fi
case "$DATA_DIR" in
  *[[:space:]]*)
    echo "VERIFORGE_SELFHOST_DATA_DIR must not contain whitespace" >&2
    exit 2
    ;;
esac
for key_value in "${VERIFORGE_AI_MODEL_API_KEY:-}" "${E2B_API_KEY:-}"; do
  case "$key_value" in
    *[[:space:]]*)
      echo "API keys must not contain whitespace" >&2
      exit 2
      ;;
  esac
done

random_hex() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 32
  else
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'
    echo
  fi
}

ensure_env_file() {
  mkdir -p "$DATA_DIR"
  if [ -f "$ENV_FILE" ]; then
    chmod 600 "$ENV_FILE"
    # Appending to a file with no trailing newline would corrupt its last
    # line; terminate it first.
    if [ -s "$ENV_FILE" ] && [ -n "$(tail -c 1 "$ENV_FILE")" ]; then
      printf '\n' >>"$ENV_FILE"
    fi
    # Append any required key an earlier partial file is missing; existing
    # values (including secrets the operator added) are never overwritten.
    if ! grep -q '^VERIFORGE_SECURITY_TOKEN=.' "$ENV_FILE"; then
      printf 'VERIFORGE_SECURITY_TOKEN=%s\n' "$(random_hex)" >>"$ENV_FILE"
    fi
    if ! grep -q '^VERIFORGE_PLATFORM_AUTH_IDENTITIES=.' "$ENV_FILE"; then
      printf 'VERIFORGE_PLATFORM_AUTH_IDENTITIES=[{"token":"%s","id":"selfhost-user","tenant_id":"selfhost-tenant","repository":"selfhost/local","role":"owner"}]\n' "$(random_hex)" >>"$ENV_FILE"
    fi
    return
  fi
  # Create with mode 0600 from the first byte (umask 077 above), writing to
  # a temp file in the same directory and renaming so a crash cannot leave
  # a half-written env file behind.
  local tmp
  tmp="$(mktemp "$ENV_FILE.tmp.XXXXXX")"
  trap 'rm -f "$tmp"' EXIT
  {
    printf 'COMPOSE_PROJECT_NAME=veriforge-selfhost\n'
    printf 'DASHBOARD_PORT=%s\n' "$PORT"
    printf 'VERIFORGE_EVAL_DATASET_DIR=%s\n' "$DATA_DIR"
    printf 'VERIFORGE_SECURITY_TOKEN=%s\n' "$(random_hex)"
    printf 'VERIFORGE_PLATFORM_AUTH_IDENTITIES=[{"token":"%s","id":"selfhost-user","tenant_id":"selfhost-tenant","repository":"selfhost/local","role":"owner"}]\n' "$(random_hex)"
    printf 'VERIFORGE_RATE_LIMIT_ALLOWLIST=localhost\n'
    printf 'VERIFORGE_PUBLIC_BASE_URL=http://127.0.0.1:%s\n' "$PORT"
    printf 'VERIFORGE_AI_MODEL_API_KEY=%s\n' "${VERIFORGE_AI_MODEL_API_KEY:-}"
    printf 'E2B_API_KEY=%s\n' "${E2B_API_KEY:-}"
  } >"$tmp"
  chmod 600 "$tmp"
  mv "$tmp" "$ENV_FILE"
  trap - EXIT
}

compose() {
  # Compose gives shell-environment variables precedence over --env-file,
  # so a stale exported DASHBOARD_PORT (or data dir / project name) would
  # silently override the env file this script prepared and polls. Unset
  # every key the script writes so the env file is the single source.
  env -u COMPOSE_PROJECT_NAME -u DASHBOARD_PORT \
    -u VERIFORGE_EVAL_DATASET_DIR -u VERIFORGE_SECURITY_TOKEN \
    -u VERIFORGE_PLATFORM_AUTH_IDENTITIES \
    -u VERIFORGE_RATE_LIMIT_ALLOWLIST -u VERIFORGE_PUBLIC_BASE_URL \
    -u VERIFORGE_AI_MODEL_API_KEY -u E2B_API_KEY \
    docker compose --env-file "$ENV_FILE" \
    -f "$ROOT_DIR/docker-compose.staging.yml" "$@"
}

if [ "$MODE" = "down" ]; then
  if [ ! -f "$ENV_FILE" ]; then
    echo "no env file at $ENV_FILE; nothing to stop" >&2
    exit 1
  fi
  compose down
  KEPT_DATA="$(sed -n 's/^VERIFORGE_EVAL_DATASET_DIR=//p' "$ENV_FILE" | tail -n 1)"
  echo "Stopped. Data (${KEPT_DATA:-$DATA_DIR}) and env file ($ENV_FILE) were kept."
  exit 0
fi

ensure_env_file

if [ "$MODE" = "dry-run" ]; then
  echo "Prepared env file: $ENV_FILE (mode 600, secrets not printed)"
  echo "Prepared data directory: $DATA_DIR"
  echo "Would run: docker compose --env-file $ENV_FILE -f $ROOT_DIR/docker-compose.staging.yml up -d --build"
  exit 0
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "docker is required: install Docker with the Compose plugin first" >&2
  exit 1
fi
if ! docker compose version >/dev/null 2>&1; then
  echo "the Docker Compose plugin is required (docker compose version failed)" >&2
  exit 1
fi

compose up -d --build

# Read the effective port back from the env file: on re-runs the file, not
# the current environment, is what Compose used.
EFFECTIVE_PORT="$(sed -n 's/^DASHBOARD_PORT=//p' "$ENV_FILE" | tail -n 1)"
case "$EFFECTIVE_PORT" in
  ''|*[!0-9]*) EFFECTIVE_PORT="$PORT" ;;
esac

echo "Waiting for the dashboard on http://127.0.0.1:$EFFECTIVE_PORT ..."
healthy=""
for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:$EFFECTIVE_PORT/healthz" >/dev/null 2>&1; then
    healthy=1
    break
  fi
  sleep 2
done
if [ -z "$healthy" ]; then
  echo "dashboard did not become healthy; inspect with:" >&2
  echo "  docker compose --env-file $ENV_FILE -f $ROOT_DIR/docker-compose.staging.yml ps" >&2
  exit 1
fi

echo "Veriforge is running (loopback only):"
echo "  Review a public PR:  http://127.0.0.1:$EFFECTIVE_PORT/review"
echo "  Workspace:           http://127.0.0.1:$EFFECTIVE_PORT/workspace"
if ! grep -q '^VERIFORGE_AI_MODEL_API_KEY=.' "$ENV_FILE"; then
  echo "Note: no VERIFORGE_AI_MODEL_API_KEY is set, so reviews complete with"
  echo "model_status \"skipped\" and empty findings. Add a key to $ENV_FILE"
  echo "and re-run this script for real model reviews."
fi
if ! grep -q '^E2B_API_KEY=.' "$ENV_FILE"; then
  echo "Note: no E2B_API_KEY is set, so workspace sandbox runs return 503."
fi
echo "The operator job queue shows built-in demo data (see README)."
echo "Stop with: ./scripts/self-host.sh --down"
