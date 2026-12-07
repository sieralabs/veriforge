#!/usr/bin/env bash
# Veriforge staging hardening proposal: intentionally plan-only.
# This script never changes SSH, UFW, Docker, users, services, or backups.
set -Eeuo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/staging-ops-hardening-plan.sh [--host HOST] [--ssh-port PORT]

Read-only local planner. It prints host-specific placeholders and checks the
repository/runtime assumptions; it does not connect to or mutate a VPS.
EOF
}

host='STAGING_HOST'
ssh_port='SSH_PORT'
while (($#)); do
  case "$1" in
    --host) [[ $# -ge 2 ]] || { echo 'missing value for --host' >&2; exit 2; }; host=$2; shift 2 ;;
    --ssh-port) [[ $# -ge 2 ]] || { echo 'missing value for --ssh-port' >&2; exit 2; }; ssh_port=$2; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ "$host" != 'STAGING_HOST' && ! "$host" =~ ^[A-Za-z0-9._:-]+$ ]]; then
  echo 'invalid --host: use STAGING_HOST or a hostname/IP without whitespace' >&2
  exit 2
fi
if [[ "$ssh_port" != 'SSH_PORT' && ! "$ssh_port" =~ ^[0-9]+$ ]] || {
  [[ "$ssh_port" != 'SSH_PORT' && "$ssh_port" -lt 1 ]] ||
  [[ "$ssh_port" != 'SSH_PORT' && "$ssh_port" -gt 65535 ]]
}; then
  echo 'invalid --ssh-port: use SSH_PORT or an integer from 1 to 65535' >&2
  exit 2
fi

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
require_file() { [[ -f "$repo_root/$1" ]] || { echo "missing repository file: $1" >&2; exit 1; }; }
require_file README.md
require_file .env.example
require_file docs/ops-staging-hardening.md

printf '%s\n' 'Veriforge staging hardening plan (READ-ONLY; no remote connection)'
printf 'Repository: %s\n' "$repo_root"
printf 'Target host placeholder: %s\n' "$host"
printf 'SSH port placeholder: %s\n\n' "$ssh_port"

printf '%s\n' 'Observed repository contract:'
printf '%s\n' '  Go platform: 8080; Python AI: 8090; Rust security gateway: 8091; dashboard: 5173'
printf '%s\n' '  Required secret name: VERIFORGE_SECURITY_TOKEN (value intentionally never displayed)'
printf '%s\n\n' '  No Dockerfile/Compose/systemd/backup manifest is currently authoritative.'

cat <<EOF
OWNER CONFIRMATION REQUIRED BEFORE MUTATION:
  - console/out-of-band recovery and a second verified SSH session
  - approved deploy username, admin key fingerprint, current SSH port
  - approved admin CIDR(s), public ingress ports, and reverse-proxy design
  - Docker runtime/service names, persistent volumes, and maintenance window
  - encrypted backup destination, key custody, RPO/RTO, and retention

READ-ONLY PREFLIGHT TO RUN ON THE VPS:
  hostnamectl
  id
  ss -lntup
  systemctl --failed --no-pager
  ufw status verbose || true
  docker version
  docker compose version 2>/dev/null || docker-compose version 2>/dev/null || true
  docker ps --format 'table {{.Names}}\\t{{.Image}}\\t{{.Ports}}\\t{{.Status}}'

OWNER-APPROVED COMMANDS TO REVIEW (NOT EXECUTED BY THIS SCRIPT):
  sudo adduser --disabled-password --gecos '' veriforge-deploy
  sudo install -d -m 0700 -o veriforge-deploy -g veriforge-deploy /home/veriforge-deploy/.ssh
  sudo install -m 0600 -o veriforge-deploy -g veriforge-deploy /path/to/approved/public-key.pub /home/veriforge-deploy/.ssh/authorized_keys
  sudo sshd -t && sudo systemctl reload ssh
  sudo ufw default deny incoming
  sudo ufw default allow outgoing
  sudo ufw allow from ADMIN_CIDR to any port $ssh_port proto tcp comment 'staging-admin-ssh'
  sudo ufw allow 443/tcp comment 'staging-tls-ingress'
  sudo ufw --force enable
  docker update --restart unless-stopped SERVICE_NAME

See docs/ops-staging-hardening.md for the reviewed SSH drop-in, Docker log rotation,
secret handling, backup/retention, internal-port, rollback, risk, and evidence checklist.

Safety check: this planner performed no SSH, UFW, Docker, user, service, or backup mutation.
EOF
