# Veriforge staging operational hardening baseline

Status: proposal only. This document does not apply SSH, UFW, Docker, backup, or service changes.

## Repository/deployment findings

The repository currently documents four local listeners: Go platform `8080`, Python AI `8090`, Rust security gateway `8091`, and dashboard `5173`. The code exposes `/healthz`; the Rust service fails closed unless `VERIFORGE_SECURITY_TOKEN` is present. There is currently no `Dockerfile`, `compose.yaml`, systemd unit, backup script, or deployment manifest in this repository. Do not infer production bind addresses, persistent volumes, database names, or public ports until the staging host owner confirms them.

The intended staging topology is:

- Public ingress: TLS reverse proxy only, normally `80/443` (prefer only `443` after certificate validation).
- Internal application listeners: bind to `127.0.0.1` or a private Docker network; do not publish `8080`, `8090`, `8091`, or `5173` to the Internet.
- The Rust security gateway is the only component that may receive the platform's security-validation traffic. Repository code and review jobs must not receive platform secrets.
- Secrets are injected at runtime from an approved secret store or a root-owned, root-readable, mode `0600` environment file outside the repository. Never commit `.env`, print it, or put token values in shell history.

## Owner confirmation gate

Before any change, the owner must confirm in writing: (1) VPS hostname/IP and an out-of-band console path, (2) current SSH port and an approved admin key fingerprint, (3) the deploy username, (4) the exact public ingress ports and source CIDRs, (5) whether Docker is already installed and which compose/project/service names are authoritative, (6) backup destination and encryption/key custody, (7) retention and restore-test schedule, and (8) a maintenance window with an operator present.

Do not proceed if there is no tested console access or if the current SSH session is the only recovery path.

## Preflight and observation (read-only)

Run as an existing privileged operator on the staging VPS. These commands do not modify state and should be captured in the change record:

```sh
hostnamectl
id
ss -lntup
systemctl --failed --no-pager
ufw status verbose || true
docker version
Docker compose version 2>/dev/null || docker-compose version 2>/dev/null || true
docker ps --format 'table {{.Names}}\t{{.Image}}\t{{.Ports}}\t{{.Status}}'
find /etc -maxdepth 2 -type f \( -name '*compose*.yml' -o -name '*compose*.yaml' \) -print 2>/dev/null
```

Do not paste `/etc/environment`, `.env` files, Docker inspect output containing environment variables, private keys, or command lines with secret values into tickets or chat.

## Baseline implementation checklist

### 1. Non-root deploy user

Owner confirmation required. Choose a unique username; the example `veriforge-deploy` is a placeholder, not a value to copy blindly.

```sh
sudo adduser --disabled-password --gecos '' veriforge-deploy
sudo usermod --append --groups docker veriforge-deploy   # only if Docker group access is approved
sudo install -d -m 0700 -o veriforge-deploy -g veriforge-deploy /home/veriforge-deploy/.ssh
sudo install -m 0600 -o veriforge-deploy -g veriforge-deploy /path/to/approved/public-key.pub /home/veriforge-deploy/.ssh/authorized_keys
sudo visudo -f /etc/sudoers.d/veriforge-deploy
```

If Docker group membership is used, treat it as root-equivalent. Prefer a narrowly scoped, reviewed sudo rule or a deployment runner with no interactive shell. Never grant passwordless unrestricted sudo merely for convenience. Validate ownership and permissions:

```sh
sudo chown -R veriforge-deploy:veriforge-deploy /home/veriforge-deploy/.ssh
sudo chmod 0700 /home/veriforge-deploy/.ssh
sudo chmod 0600 /home/veriforge-deploy/.ssh/authorized_keys
```

### 2. SSH key-only policy

Owner confirmation and a second verified session required. First open a new SSH session using the new key; only then change policy. Preserve the existing root/console recovery path until the new session and rollback have been tested.

Create a drop-in, preserving the current port unless the owner approved a port change. Use a unique `APPROVED_CHANGE_ID` for each approved SSH change and reuse that same identifier only for retries of that change. The per-change record captures whether a same-named drop-in existed before the first attempt; a retry must not overwrite the record, and a later approved change must use a new record:

```sh
CHANGE_ID='APPROVED_CHANGE_ID'
case "$CHANGE_ID" in
  ''|*/*|*[!A-Za-z0-9._-]*) echo 'invalid APPROVED_CHANGE_ID' >&2; exit 1 ;;
esac
RECORD="/var/backups/veriforge-ssh/${CHANGE_ID}"
DROPIN='/etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf'
sudo install -d -m 0700 /var/backups/veriforge-ssh
write_ssh_state_record() {
  state="$1"
  tmp="$RECORD/.state-write.tmp"
  if ! printf '%s\n' "$state" | sudo tee "$tmp" >/dev/null; then
    sudo rm -f "$tmp"
    echo 'SSH recovery state write failed; not overwriting the active drop-in' >&2
    exit 1
  fi
  if ! sudo mv -f "$tmp" "$RECORD/state"; then
    sudo rm -f "$tmp"
    echo 'SSH recovery state publish failed; not overwriting the active drop-in' >&2
    exit 1
  fi
}
if sudo test -e "$RECORD/state"; then
  if ! recovery_state=$(sudo cat "$RECORD/state" 2>/dev/null); then
    echo 'SSH recovery state is unreadable; not overwriting the active drop-in' >&2
    exit 1
  fi
  case "$recovery_state" in
    present|absent) ;;
    *) echo 'SSH recovery state is invalid; not overwriting the active drop-in' >&2; exit 1 ;;
  esac
  if [[ "$recovery_state" = 'present' ]] && ! sudo test -e "$RECORD/dropin"; then
    echo 'SSH recovery copy is missing; not overwriting the active drop-in' >&2
    exit 1
  fi
else
  sudo install -d -m 0700 "$RECORD"
  if sudo test -e "$DROPIN"; then
    if ! sudo cp -a "$DROPIN" "$RECORD/dropin"; then
      echo 'SSH recovery copy failed; not overwriting the active drop-in' >&2
      exit 1
    fi
    write_ssh_state_record present
  else
    write_ssh_state_record absent
  fi
fi
sudo install -d -m 0755 /etc/ssh/sshd_config.d
sudo tee "$DROPIN" >/dev/null <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
PubkeyAuthentication yes
MaxAuthTries 3
LoginGraceTime 20
EOF
sudo sshd -t
# Inspect conflicting assignments, then require the effective parser output
# before reloading. Resolve any earlier yes value or applicable Match block first.
sudo grep -RniE '^\s*(PasswordAuthentication|KbdInteractiveAuthentication|ChallengeResponseAuthentication)\b' /etc/ssh/sshd_config /etc/ssh/sshd_config.d/ || true
sudo sshd -T | grep -E '^(passwordauthentication|kbdinteractiveauthentication) '
test "$(sudo sshd -T | awk '$1 == "passwordauthentication" {print $2}')" = 'no' &&
  test "$(sudo sshd -T | awk '$1 == "kbdinteractiveauthentication" {print $2}')" = 'no' &&
  sudo systemctl reload ssh
```

When a `Match` block can apply, also check the effective result with `sudo sshd -T -C user=<user>,addr=<source-address>,host=<host>` for each relevant user and source address before reload.

`PermitRootLogin no` must not be applied until a tested non-root administrative path exists. Validate from a separate terminal:

```sh
ssh -o IdentitiesOnly=yes -o PreferredAuthentications=publickey -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o StrictHostKeyChecking=yes veriforge-deploy@STAGING_HOST 'test "$(id -u)" -ne 0 && id -u && hostname'
```

Rollback, only from console or a still-open verified privileged session:

```sh
CHANGE_ID='APPROVED_CHANGE_ID'
RECORD="/var/backups/veriforge-ssh/${CHANGE_ID}"
DROPIN='/etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf'
case "$(sudo cat "$RECORD/state")" in
  present) sudo cp -a "$RECORD/dropin" "$DROPIN" ;;
  absent) sudo rm -f "$DROPIN" ;;
  *) echo 'missing or invalid SSH recovery record' >&2; exit 1 ;;
esac
sudo sshd -t && sudo systemctl reload ssh
```

### 3. UFW default-deny firewall

Owner confirmation required for exact source CIDRs. Never run this as an unreviewed paste. Confirm the SSH allow rule before enabling UFW; otherwise the operator can lock out the host.

```sh
# First capture both active and saved rules plus the default policies in the
# change record. `ufw status numbered` does not enumerate saved rules while UFW
# is inactive, so `ufw show added` is required before recording whether each
# desired rule already exists. These values must be yes or no before continuing.
sudo ufw status numbered || true
sudo ufw show added || true
sudo grep -E '^DEFAULT_(INPUT|OUTPUT|FORWARD)_POLICY=' /etc/default/ufw
sudo ufw status | head -n 1
# Translate the file values to lowercase UFW verbs when recording them:
# ACCEPT becomes allow, DROP becomes deny, and REJECT becomes reject.
SSH_RULE_PREEXISTING='REPLACE_WITH_YES_OR_NO'
TLS_RULE_PREEXISTING='REPLACE_WITH_YES_OR_NO'
HTTP_RULE_PREEXISTING='REPLACE_WITH_YES_OR_NO'
HTTP_RULE_ADDED_BY_CHANGE='REPLACE_WITH_YES_OR_NO'
PRIOR_INCOMING_POLICY='REPLACE_WITH_ALLOW_DENY_OR_REJECT'
PRIOR_OUTGOING_POLICY='REPLACE_WITH_ALLOW_DENY_OR_REJECT'
UFW_WAS_ACTIVE='REPLACE_WITH_YES_OR_NO'
for value in "$SSH_RULE_PREEXISTING" "$TLS_RULE_PREEXISTING" "$HTTP_RULE_PREEXISTING" "$HTTP_RULE_ADDED_BY_CHANGE" "$UFW_WAS_ACTIVE"; do
  case "$value" in
    yes|no) ;;
    *) echo 'record each UFW rule and active state as yes or no before continuing' >&2; exit 1 ;;
  esac
done
for value in "$PRIOR_INCOMING_POLICY" "$PRIOR_OUTGOING_POLICY"; do
  case "$value" in
    allow|deny|reject) ;;
    *) echo 'record prior UFW default policies as allow, deny, or reject before continuing' >&2; exit 1 ;;
  esac
done
# Persist the per-change rule state. Reuse the same APPROVED_CHANGE_ID only for
# retries of this change; use a new identifier for a later approved change.
CHANGE_ID='APPROVED_CHANGE_ID'
case "$CHANGE_ID" in
  ''|*/*|*[!A-Za-z0-9._-]*) echo 'invalid APPROVED_CHANGE_ID' >&2; exit 1 ;;
esac
RECORD="/var/backups/veriforge-ufw/${CHANGE_ID}"
sudo install -d -m 0700 /var/backups/veriforge-ufw "$RECORD"
record_recovery_value() {
  file="$1"
  expected="$2"
  if ! sudo test -e "$file"; then
    tmp="${file}.write-tmp"
    if ! printf '%s\n' "$expected" | sudo tee "$tmp" >/dev/null; then
      sudo rm -f "$tmp"
      echo "failed to write UFW recovery record $file" >&2
      return 1
    fi
    if ! sudo mv -f "$tmp" "$file"; then
      sudo rm -f "$tmp"
      echo "failed to publish UFW recovery record $file" >&2
      return 1
    fi
  fi
  if ! actual=$(sudo cat "$file" 2>/dev/null); then
    echo "failed to read UFW recovery record $file" >&2
    return 1
  fi
  printf '%s\n' "$actual"
}
record_recovery_decision() {
  file="$1"
  expected="$2"
  if sudo test -e "$file"; then
    if ! actual=$(sudo cat "$file" 2>/dev/null); then
      echo "failed to read UFW recovery record $file" >&2
      return 1
    fi
    if [[ "$actual" != "$expected" ]]; then
      echo "HTTP recovery decision changed from $actual to $expected; roll back the original change identifier and verify restored state before using a new one" >&2
      return 1
    fi
    printf '%s\n' "$actual"
    return 0
  fi
  record_recovery_value "$file" "$expected"
}
# Existing records win on retry, so a partially applied change cannot replace
# the original pre-change values with the hardened values now visible on the host.
SSH_RULE_PREEXISTING=$(record_recovery_value "$RECORD/ssh-rule-preexisting" "$SSH_RULE_PREEXISTING") || exit 1
TLS_RULE_PREEXISTING=$(record_recovery_value "$RECORD/tls-rule-preexisting" "$TLS_RULE_PREEXISTING") || exit 1
HTTP_RULE_PREEXISTING=$(record_recovery_value "$RECORD/http-rule-preexisting" "$HTTP_RULE_PREEXISTING") || exit 1
HTTP_RULE_ADDED_BY_CHANGE=$(record_recovery_decision "$RECORD/http-rule-added" "$HTTP_RULE_ADDED_BY_CHANGE") || exit 1
PRIOR_INCOMING_POLICY=$(record_recovery_value "$RECORD/prior-incoming-policy" "$PRIOR_INCOMING_POLICY") || exit 1
PRIOR_OUTGOING_POLICY=$(record_recovery_value "$RECORD/prior-outgoing-policy" "$PRIOR_OUTGOING_POLICY") || exit 1
UFW_WAS_ACTIVE=$(record_recovery_value "$RECORD/ufw-was-active" "$UFW_WAS_ACTIVE") || exit 1
for value in "$SSH_RULE_PREEXISTING" "$TLS_RULE_PREEXISTING" "$HTTP_RULE_PREEXISTING" "$HTTP_RULE_ADDED_BY_CHANGE" "$UFW_WAS_ACTIVE"; do
  case "$value" in
    yes|no) ;;
    *) echo 'missing or invalid UFW recovery record' >&2; exit 1 ;;
  esac
done
for value in "$PRIOR_INCOMING_POLICY" "$PRIOR_OUTGOING_POLICY"; do
  case "$value" in
    allow|deny|reject) ;;
    *) echo 'missing or invalid UFW default-policy recovery record' >&2; exit 1 ;;
  esac
done

sudo ufw default deny incoming
sudo ufw default allow outgoing
# Desired-rule application is idempotent; UFW skips exact duplicates. This lets
# a retry finish remaining steps without mistaking partial progress for the
# original pre-change state.
sudo ufw allow from ADMIN_CIDR to any port SSH_PORT proto tcp comment 'staging-admin-ssh'
sudo ufw allow 443/tcp comment 'staging-tls-ingress'
# Add 80/tcp only when required for ACME HTTP-01 or an approved redirect, only
# when it did not pre-exist, and only after recording HTTP_RULE_ADDED_BY_CHANGE=yes:
# sudo ufw allow 80/tcp comment 'staging-http-redirect-acme'

# Reconcile existing rules before enabling. Verify that the restricted admin
# rule exists, then delete only owner-approved overly broad rules that allow
# SSH_PORT/tcp from Anywhere. Use the numbered rule output; do not delete
# unknown rules or reset UFW.
sudo ufw status numbered
# sudo ufw delete RULE_NUMBER_FOR_APPROVED_OVERLY_BROAD_SSH_RULE

sudo ufw --force enable
sudo ufw status numbered
sudo ufw status verbose
# Acceptance requires SSH_PORT/tcp to be allowed only from ADMIN_CIDR. If an
# unrestricted SSH rule remains, stop and reconcile it before exposing the host.
```

Do not allow `8080`, `8090`, `8091`, `5173`, database ports, Docker API (`2375/2376`), or unrestricted SSH. If an internal monitoring system needs health checks, allow its fixed private CIDR only and document the source.

Rollback must restore the captured defaults and remove only rules this session
added, identified by their exact comment/rule. Never use `ufw reset` or a
blanket allow-all; preserve pre-existing rules and disabled/enabled state:

```sh
sudo ufw status numbered
# Use the durable pre-apply yes/no values recorded for this approved change.
# Delete a desired rule only when this change added it; preserve rules that
# predated it.
CHANGE_ID='APPROVED_CHANGE_ID'
RECORD="/var/backups/veriforge-ufw/${CHANGE_ID}"
SSH_RULE_PREEXISTING=$(sudo cat "$RECORD/ssh-rule-preexisting")
TLS_RULE_PREEXISTING=$(sudo cat "$RECORD/tls-rule-preexisting")
HTTP_RULE_PREEXISTING=$(sudo cat "$RECORD/http-rule-preexisting")
HTTP_RULE_ADDED_BY_CHANGE=$(sudo cat "$RECORD/http-rule-added")
PRIOR_INCOMING_POLICY=$(sudo cat "$RECORD/prior-incoming-policy")
PRIOR_OUTGOING_POLICY=$(sudo cat "$RECORD/prior-outgoing-policy")
UFW_WAS_ACTIVE=$(sudo cat "$RECORD/ufw-was-active")
for value in "$SSH_RULE_PREEXISTING" "$TLS_RULE_PREEXISTING" "$HTTP_RULE_PREEXISTING" "$HTTP_RULE_ADDED_BY_CHANGE" "$UFW_WAS_ACTIVE"; do
  case "$value" in
    yes|no) ;;
    *) echo 'missing or invalid UFW recovery record' >&2; exit 1 ;;
  esac
done
for value in "$PRIOR_INCOMING_POLICY" "$PRIOR_OUTGOING_POLICY"; do
  case "$value" in
    allow|deny|reject) ;;
    *) echo 'missing or invalid UFW default-policy recovery record' >&2; exit 1 ;;
  esac
done
if ! sudo ufw default "$PRIOR_INCOMING_POLICY" incoming; then
  echo 'failed to restore prior UFW incoming default; stopping rollback' >&2
  exit 1
fi
if ! sudo ufw default "$PRIOR_OUTGOING_POLICY" outgoing; then
  echo 'failed to restore prior UFW outgoing default; stopping rollback' >&2
  exit 1
fi
if [[ "$SSH_RULE_PREEXISTING" = 'no' ]]; then
  sudo ufw delete allow from ADMIN_CIDR to any port SSH_PORT proto tcp
fi
if [[ "$TLS_RULE_PREEXISTING" = 'no' ]]; then
  sudo ufw delete allow 443/tcp
fi
if [[ "$HTTP_RULE_ADDED_BY_CHANGE" = 'yes' && "$HTTP_RULE_PREEXISTING" = 'no' ]]; then
  sudo ufw delete allow 80/tcp
fi
if [[ "$UFW_WAS_ACTIVE" = 'yes' ]]; then
  if ! sudo ufw --force enable; then
    echo 'failed to restore UFW active state' >&2
    exit 1
  fi
else
  if ! sudo ufw disable; then
    echo 'failed to restore UFW inactive state' >&2
    exit 1
  fi
fi
# Re-add only previously existing rules if required during incident response.
```

### 4. Internal ports and reverse proxy

Owner confirmation required because this repository does not provide a production reverse-proxy config. Bind each application to loopback/private network, or publish only on an isolated Docker network. Verify with `ss -lntup` that no application listener is on `0.0.0.0` unless deliberately fronted and firewall-restricted. The reverse proxy should terminate TLS, enforce request size/time limits, and route only approved paths. Health endpoints should not expose secrets or detailed diagnostics.

A deployment must fail closed if required secret variables are absent. Use an external file with strict permissions, for example:

```sh
sudo install -d -m 0750 -o root -g veriforge-deploy /etc/veriforge
sudo install -m 0600 -o root -g root /securely-provisioned/veriforge-staging.env /etc/veriforge/staging.env
test "$(sudo stat -c '%a %U %G' /etc/veriforge/staging.env)" = '600 root root'
sudo grep -Eq '^VERIFORGE_SECURITY_TOKEN=[^[:space:]]+$' /etc/veriforge/staging.env
```

The provisioning mechanism must write the token without echoing it. Do not use `set -x`; do not pass secrets as command-line arguments.

### 5. Docker log rotation and restart policy (only if Docker is the approved runtime)

Owner confirmation required because no Docker deployment is currently tracked in this repository. Prefer an explicit Compose/service definition reviewed in version control. Use bounded JSON-file logs per container/service if the daemon is the chosen runtime; a daemon default alone does not reconcile existing containers:

```json
{
  "log-driver": "json-file",
  "log-opts": {"max-size": "10m", "max-file": "5"}
}
```

For each approved container, capture its current logging driver/options, then
set the reviewed per-container values (or use the equivalent Compose `logging`
block) and recreate the container if required. Do not silently change unrelated
containers. A daemon default applies only to newly created containers; restarting
the daemon does not retrofit existing containers. Validate the effective
per-container result after recreation:

```sh
docker inspect --format '{{.HostConfig.LogConfig.Type}} {{json .HostConfig.LogConfig.Config}}' SERVICE_NAME
```

The output must show `json-file` with the approved `max-size` and `max-file`
values for every in-scope service before the change is accepted.

```yaml
services:
  APPROVED_SERVICE:
    logging:
      driver: json-file
      options:
        max-size: 10m
        max-file: "5"
```

Install a merged daemon configuration only when separately approved, then validate and restart Docker during a maintenance window:

```sh
sudo cp -a /etc/docker/daemon.json /etc/docker/daemon.json.bak.$(date -u +%Y%m%dT%H%M%SZ) 2>/dev/null || true
sudoedit /etc/docker/daemon.json
sudo systemctl restart docker
sudo docker info --format '{{.LoggingDriver}}'
```

Set restart policy per service, not blindly for one-shot jobs. Capture the
current policy before changing it, including maximum retries:

```sh
docker inspect --format '{{.HostConfig.RestartPolicy.Name}} {{.HostConfig.RestartPolicy.MaximumRetryCount}}' SERVICE_NAME
docker update --restart unless-stopped SERVICE_NAME
```

For Compose, the reviewed service definition should use `restart: unless-stopped`, `init: true`, health checks, no host-published internal ports, and read-only filesystem/capabilities where compatible. Capture the current service/image/config before changing it; rollback must restore the captured restart policy (including its retry count), not blindly use `--restart no`, followed by restoring the previously approved compose/image version. A Docker daemon restart can interrupt all containers, so confirm blast radius first.

### 6. Backup, encryption, retention, and restore

Owner confirmation required for data classification, destination, encryption key ownership, RPO/RTO, and legal retention. Back up configuration metadata and persistent data, but exclude transient logs/cache. Never back up or print secrets in plaintext. A minimum staging baseline is:

- encrypted off-host destination;
- daily backup, with at least 7 daily, 4 weekly, and 3 monthly recovery points;
- least-privilege backup identity and immutable/versioned destination where available;
- a monthly restore test to an isolated path/host, with a recorded checksum and service health test;
- alerting on failed, late, or unexpectedly small backups.

Example operator-run skeleton; replace placeholders only in a private change record, not in repository files:

Concurrent runs are not allowed. The lock is mandatory, and a second run must exit rather than queue or reuse the same timestamped path:

Create or verify a dedicated `veriforge-backup` identity before use. Do not run
the backup as a shared operator account. The directory is provisioned once for
that identity; later runs verify it rather than changing ownership while another
run may hold the lock:

```sh
if ! sudo test -d /var/lib/veriforge-backup; then
  sudo install -d -m 0700 -o veriforge-backup -g veriforge-backup /var/lib/veriforge-backup
fi
if test "$(sudo stat -c '%U:%G:%a' /var/lib/veriforge-backup)" = 'veriforge-backup:veriforge-backup:700'; then
  sudo -u veriforge-backup bash <<'BACKUP'
(
set -Eeuo pipefail
umask 077
STAMP=$(date -u +%Y%m%dT%H%M%SZ)
DEST='approved-encrypted-offhost:/veriforge/staging/'
SRC='/approved/persistent-data/'
ARCHIVE="/var/lib/veriforge-backup/veriforge-staging-${STAMP}.tar.zst"
LOCK='/var/lib/veriforge-backup/.veriforge-staging.lock'
BACKUP_COMPLETE=0
ARCHIVE_CREATED_BY_SESSION=0
exec 9>"$LOCK"
if ! flock -n 9; then
  echo 'another veriforge backup run is already active' >&2
  exit 1
fi
if [[ -e "$ARCHIVE" || -e "${ARCHIVE}.sha256" ]]; then
  echo 'refusing to overwrite an existing backup path' >&2
  exit 1
fi
WORKDIR=$(mktemp -d /var/lib/veriforge-backup/.work.XXXXXX)
TMP_ARCHIVE="$WORKDIR/archive.tar.zst"
TMP_CHECKSUM="$WORKDIR/archive.sha256"
cleanup() {
  rm -f -- "$TMP_ARCHIVE" "$TMP_CHECKSUM"
  rmdir "$WORKDIR" 2>/dev/null || true
  if (( ARCHIVE_CREATED_BY_SESSION && ! BACKUP_COMPLETE )); then
    rm -f -- "$ARCHIVE" "${ARCHIVE}.sha256"
  fi
}
trap cleanup EXIT
if ! tar --exclude='*.log' --exclude='cache' -C "$SRC" -cf - . | zstd -T0 -19 -o "$TMP_ARCHIVE"; then
  echo 'backup archive pipeline failed; removing the incomplete local result' >&2
  exit 1
fi
# `ln` atomically fails if the final path appeared after the preflight check.
ln -- "$TMP_ARCHIVE" "$ARCHIVE"
rm -f -- "$TMP_ARCHIVE"
ARCHIVE_CREATED_BY_SESSION=1
sha256sum "$ARCHIVE" > "$TMP_CHECKSUM"
ln -- "$TMP_CHECKSUM" "${ARCHIVE}.sha256"
rm -f -- "$TMP_CHECKSUM"
# Upload with the approved encrypted backup client; never put credentials in this command.
# Set BACKUP_COMPLETE=1 only after the upload, remote checksum verification, and
# any restore-point registration succeed. Apply retention only after that point.
# Cleanup removes only this session's newly-created archive; it never removes a
# pre-existing path, and removes a partial/failed local result on error.
if (( BACKUP_COMPLETE != 1 )); then
  echo 'backup did not record completion; the local archive was removed' >&2
  exit 1
fi
)
BACKUP
else
  echo 'backup directory is not owned by veriforge-backup with mode 0700' >&2
  false
fi
```

Rollback of a bad deployment is not “restore blindly”: stop the affected service, preserve incident evidence, restore into an isolated location first, verify checksum and schema compatibility, then promote with owner approval.

### 7. Deployment and rollback contract

Every staging release must record git commit, image digest (if applicable), migration status, health-check results, and operator/owner approval. A safe sequence is:

```sh
git fetch --prune origin
git rev-parse --verify APPROVED_COMMIT
# Build/pull the approved artifact; pin by digest where Docker is used.
# Run migrations only when a reviewed, reversible migration plan exists.
# Start/restart one service at a time, then check:
curl --fail --silent --show-error https://STAGING_HOST/healthz
ss -lntup
sudo journalctl -u APPROVED_UNIT --since '-10 min' --no-pager
```

Rollback command depends on the confirmed runtime. For systemd, restore the previous unit/artifact and run `sudo systemctl daemon-reload && sudo systemctl restart APPROVED_UNIT`. For Compose, redeploy the previous reviewed commit/image digest. Do not run an unreviewed `docker system prune`, delete volumes, or reset firewall rules during rollback.

## Risks and explicit approvals

- SSH/UFW changes can permanently lock out operators; require console access, a second tested session, exact CIDRs, and owner approval.
- Docker group access is effectively root; require security approval or avoid it.
- Docker daemon restart interrupts unrelated workloads; require a maintenance window.
- Binding services to loopback/private networks can break monitoring or reverse proxy routing; verify dependencies first.
- Secret rotation can invalidate active requests; coordinate rotation and restart order, and never log the value.
- Backup retention can create cost/compliance exposure; owner must approve retention, encryption, and deletion policy.
- Automatic restart can create crash loops and hide regressions; pair it with health checks, alerting, and rollback criteria.
- This repository has no authoritative production deployment definition yet; adding a Compose/systemd configuration without owner-provided runtime facts would be unsafe.

## Acceptance evidence

The change is complete only when the owner has approved the host-specific values and the operator has recorded: a successful non-root key-only login, `sshd -t`, effective `sshd -T` output showing password and keyboard-interactive authentication disabled, final `ufw status verbose` showing SSH allowed only from the approved admin CIDR, no public exposure of internal ports, bounded Docker logs on every in-scope container (if applicable), one successful backup plus checksum, one documented restore test, service health responses, and a tested rollback path. No secret values belong in that evidence.
