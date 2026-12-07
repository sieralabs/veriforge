# GitHub webhook integration

`POST /v1/webhooks/github` accepts native GitHub deliveries directly. It reads at most 1 MiB and verifies `X-Hub-Signature-256` with constant-time HMAC-SHA256 over the exact raw request body, as GitHub documents. `X-GitHub-Delivery` and `X-GitHub-Event` are required routing/deduplication metadata, but are not treated as signed freshness or authenticity claims. Replay protection uses the authenticated body digest as the idempotency key, with tenant ownership and bounded terminal retention supplied by the orchestrator.

An optional trusted-relay mode may be enabled in code with `TrustedRelayFreshness`. Only that explicitly configured mode accepts `X-Veriforge-Timestamp` and verifies the private relay envelope over body, timestamp, delivery, and event. The public/native GitHub path does not require or invent this header. No relay is assumed by the default environment configuration.

Repository authorization is an explicit allowlist configured by `VERIFORGE_GITHUB_ALLOWED_REPOSITORIES`; an empty allowlist denies all webhook events. `VERIFORGE_GITHUB_WEBHOOK_TENANT` is required and binds every webhook-created job to one tenant. Authentication failures return `401`, authorization failures return `403`, unsupported events return `400`, and body-limit failures return `413`.

Only `pull_request` actions `opened`, `reopened`, and `synchronize`, plus `check_run` actions `requested` and `rerequested`, are accepted. A first accepted delivery returns `202` with status `queued`; the same authenticated body returns `200`. `202` means durable/in-memory admission to the queue contract, not execution or completed review.

## Queue contract and worker limitation

This repository intentionally exposes the orchestrator queue contract (`SubmitOwned`, `Claim`, `Complete`, and `Fail`) but does not ship a worker/consumer or claim loop. Deployments must provide a consumer that claims queued jobs and reports terminal state using the generation token; no downstream execution API is defined here, so adding an internal worker would risk claiming work without being able to perform or attest the review. The service therefore must not describe `202` as executed; status remains `queued` until an external consumer acts. Production can opt into restart-safe file persistence with `VERIFORGE_PLATFORM_STATE_PATH`; the in-memory HTTP handler remains suitable for the contract/readiness harness.
