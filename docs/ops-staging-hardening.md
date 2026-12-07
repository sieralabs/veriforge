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

Create a drop-in, preserving the current port unless the owner approved a port change. Before replacing a same-named drop-in, preserve its exact contents and metadata in an operator-approved recovery location; do not overwrite that recovery copy on a retry:

```sh
sudo install -d -m 0755 /etc/ssh/sshd_config.d
if sudo test -e /etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf && ! sudo test -e /var/backups/60-veriforge-staging-hardening.conf.previous; then
  sudo cp -a /etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf /var/backups/60-veriforge-staging-hardening.conf.previous
fi
sudo tee /etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf >/dev/null <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
PubkeyAuthentication yes
MaxAuthTries 3
LoginGraceTime 20
EOF
sudo sshd -t
sudo systemctl reload ssh
```

`PermitRootLogin no` must not be applied until a tested non-root administrative path exists. Validate from a separate terminal:

```sh
ssh -o IdentitiesOnly=yes -o PreferredAuthentications=publickey -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o StrictHostKeyChecking=yes veriforge-deploy@STAGING_HOST 'test "$(id -u)" -ne 0 && id -u && hostname'
```

Rollback, only from console or a still-open verified privileged session:

```sh
if sudo test -e /var/backups/60-veriforge-staging-hardening.conf.previous; then
  sudo cp -a /var/backups/60-veriforge-staging-hardening.conf.previous /etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf
else
  sudo rm -f /etc/ssh/sshd_config.d/60-veriforge-staging-hardening.conf
fi
sudo sshd -t && sudo systemctl reload ssh
```

### 3. UFW default-deny firewall

Owner confirmation required for exact source CIDRs. Never run this as an unreviewed paste. Confirm the SSH allow rule before enabling UFW; otherwise the operator can lock out the host.

```sh
# First capture `ufw status numbered` and the default policies. Reconcile only
# the owner-approved desired rules; do not reset UFW or delete unknown rules.
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow from ADMIN_CIDR to any port SSH_PORT proto tcp comment 'staging-admin-ssh'
sudo ufw allow 443/tcp comment 'staging-tls-ingress'
# Add 80/tcp only when required for ACME HTTP-01 or an approved redirect:
# sudo ufw allow 80/tcp comment 'staging-http-redirect-acme'
sudo ufw --force enable
sudo ufw status numbered
```

Do not allow `8080`, `8090`, `8091`, `5173`, database ports, Docker API (`2375/2376`), or unrestricted SSH. If an internal monitoring system needs health checks, allow its fixed private CIDR only and document the source.

Rollback must restore the captured defaults and remove only rules this session
added, identified by their exact comment/rule. Never use `ufw reset` or a
blanket allow-all; preserve pre-existing rules and disabled/enabled state:

```sh
sudo ufw status numbered
sudo ufw delete allow from ADMIN_CIDR to any port SSH_PORT proto tcp
sudo ufw delete allow 443/tcp
# Restore the captured defaults/state and re-add only previously existing rules
# if required during incident response.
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
containers. A daemon default applies only to newly created containers.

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

```sh
set -Eeuo pipefail
umask 077
STAMP=$(date -u +%Y%m%dT%H%M%SZ)
DEST='approved-encrypted-offhost:/veriforge/staging/'
SRC='/approved/persistent-data/'
ARCHIVE="/var/lib/veriforge-backup/veriforge-staging-${STAMP}.tar.zst"
BACKUP_COMPLETE=0
if [[ -e "$ARCHIVE" || -e "${ARCHIVE}.sha256" ]]; then
  echo "refusing to overwrite an existing backup path" >&2
  exit 1
fi
ARCHIVE_CREATED_BY_SESSION=1
cleanup() { if (( ARCHIVE_CREATED_BY_SESSION && ! BACKUP_COMPLETE )); then rm -f -- "$ARCHIVE" "${ARCHIVE}.sha256"; fi; }
trap cleanup EXIT
tar --exclude='*.log' --exclude='cache' -C "$SRC" -cf - . | zstd -T0 -19 -o "$ARCHIVE"
sha256sum "$ARCHIVE" > "${ARCHIVE}.sha256"
# Upload with the approved encrypted backup client; never put credentials in this command.
# Set BACKUP_COMPLETE=1 only after the upload, remote checksum verification, and
# any restore-point registration succeed. Apply retention only after that point.
# Cleanup removes only this session's newly-created archive; it never removes a
# pre-existing path, and removes a partial/failed local result on error.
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

The change is complete only when the owner has approved the host-specific values and the operator has recorded: a successful non-root key-only login, `sshd -t`, final `ufw status verbose`, no public exposure of internal ports, bounded Docker logs (if applicable), one successful backup plus checksum, one documented restore test, service health responses, and a tested rollback path. No secret values belong in that evidence.
