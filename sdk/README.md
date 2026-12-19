# @sieralabsveriforge/sdk

Typed TypeScript client for Veriforge's open, unauthenticated PR review API.
It sends no API key, account token, or signup material.

## Use

```ts
import { VeriforgeClient } from "@sieralabsveriforge/sdk";

const client = new VeriforgeClient({
  baseUrl: process.env.VERIFORGE_BASE_URL, // defaults to https://veriforge.sieralabs.com
});

const result = await client.submitPullRequestReview(
  "https://github.com/owner/repo/pull/123",
  { mode: "review", wait: true, waitSeconds: 600 },
);

if (result.status !== "completed" && result.status !== "failed" && result.status !== "cancelled") {
  const finished = await client.getOpenReview(result.job_id);
  console.log(finished.findings);
}
```

`submitDiffReview(diff, options)` accepts a unified diff instead of a pull
request URL. `wait: false` returns quickly with `202 Accepted` semantics; poll
`getOpenReview(job_id)` until the status is terminal. When open-review recording is enabled, terminal results remain available through polling after short-lived in-memory lifecycle entries are evicted, subject to the recording retention budget.

`reportBug({ title, description, category?, reviewId?, repo?, url?, contact? })`
submits an unauthenticated bug report to `POST /v1/open/bug-reports` and returns
`{ id, status: "received", ... }`. `getBugReport(id)` fetches a submitted report
by ID from `GET /v1/open/bug-reports/{id}`.

The default base URL is the public Veriforge service.
Set `VERIFORGE_BASE_URL` (or pass `baseUrl`) when calling from another machine.
Remote base URLs must use HTTPS; plaintext HTTP is accepted only for loopback
addresses such as `localhost`, `127.0.0.1`, or `::1`.

## Partial reviews (truncation)

Review limits are 50 files, 2,000,000 characters, and 20 chunks. Input over
the limits is truncated and the result is a **partial review**: check
`result.truncation.partial` and `result.truncation.summary` (reasons,
received-versus-reviewed counts, dropped file names). Findings cover only
the reviewed portion; no findings there is not proof the dropped portion is
clean. Never present a partial review as a full or clean review.
