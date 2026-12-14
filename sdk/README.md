# @sieralabsveriforge/sdk

Typed TypeScript client for Veriforge's open, unauthenticated PR review API.
It sends no API key, account token, or signup material.

## Use

```ts
import { VeriforgeClient } from "@sieralabsveriforge/sdk";

const client = new VeriforgeClient({
  baseUrl: process.env.VERIFORGE_BASE_URL, // defaults to http://127.0.0.1:8088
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

The default base URL is the staging dashboard listener on the Veriforge host.
Set `VERIFORGE_BASE_URL` (or pass `baseUrl`) when calling from another machine.
Remote base URLs must use HTTPS; plaintext HTTP is accepted only for loopback
addresses such as `localhost`, `127.0.0.1`, or `::1`.
