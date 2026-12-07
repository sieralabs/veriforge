# Dashboard adapter boundary

The dashboard consumes the local `ReviewJobAdapter` contract from `apps/dashboard/src/adapter.ts`. The contract is versioned as `dashboard-adapter/v1`; every job must carry that `contract_version`, and the normalizer rejects unknown versions or malformed nested data rather than displaying partial or fabricated evidence. The adapter models `retrying` and `recovering` lifecycle states plus recovery metadata, finding evidence, logs, reproduction, provenance, cancellation state, and safe job errors.

The UI does not call a backend directly and does not persist credentials. Demo mode remains the default. Set `VITE_VERIFORGE_DASHBOARD_ADAPTER=live` and provide an absolute `http://` or `https://` `VITE_VERIFORGE_API_BASE_URL` plus the published `VITE_VERIFORGE_REVIEWS_PATH` list path to enable live listing. Relative bases such as `/api` are not supported because the adapter must bind every request to the configured service origin; they fail closed as configuration errors before network access. No list path is invented when configuration omits it: `listJobs()` returns a visible `contract_unwired` error instead.

## Optional capabilities

`ReviewJobAdapter` exposes listing as the required capability. `getJob`, `cancelJob`, `retryJob`, `getLogs`, `getReproduction`, and `getProvenance` are explicit optional capabilities. The HTTP adapter only exposes a capability when its corresponding path is configured; it does not assume endpoints for cancellation, retry, logs, reproduction, or provenance. Configure paths with a `:jobId` placeholder only after the corresponding backend contract is published:

- `VITE_VERIFORGE_CANCEL_PATH`
- `VITE_VERIFORGE_RETRY_PATH`
- `VITE_VERIFORGE_LOGS_PATH`
- `VITE_VERIFORGE_REPRODUCTION_PATH`
- `VITE_VERIFORGE_PROVENANCE_PATH`

`VITE_VERIFORGE_API_BASE_URL` and all paths are integration configuration, not claims that those backend routes currently exist. Until they are wired, controls are absent and the local contract tests cover the boundary using mocked fetch responses. The current list contract carries evidence inline; the dashboard does not call or claim a separate evidence endpoint unless a separately published optional capability is explicitly configured.

## Authentication and errors

An embedding application may provide `getAccessToken` to `createHttpAdapter`; the dashboard does not read tokens from local storage, print authorization headers, or include credentials in error messages. Bearer authentication is rejected unless the service URL uses HTTPS. HTTP 401 and 403 responses become safe user-facing states. Network and server failures are retryable; invalid JSON, unsupported versions, malformed jobs, and malformed evidence fail closed as `invalid_response`.

Live adapters poll every five seconds. This remains a polling interface until a streaming/event contract exists. A future adapter can implement the same versioned local interfaces without changing the dashboard.
