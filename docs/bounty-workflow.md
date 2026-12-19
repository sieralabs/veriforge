# Bounty Outcome Recording & Pre-Submit Advisory Dedupe

This document covers two read-only / metadata-only building blocks that pair
with [Full Codebase Audit Mode](audit-mode.md) and the
[E2B PoC Prover](poc-prover.md):

1. **Bounty outcome recording hook (`POST /v1/outcomes/bounty` and `POST /v1/outcomes` with `source: "bounty"`)**
2. **Read-only pre-submit advisory dedupe check (`POST /v1/audits/dedupe`)**

Veriforge never submits reports to external programs, never creates accounts,
and never stores source code in the Outcome Bank.

## Bounty Outcome Recording

`POST /v1/outcomes/bounty` (authenticated; accepts personal `vf_live_` API key,
platform bearer token, or dashboard session cookie with CSRF; `8 KiB`
metadata-only cap; strict `DisallowUnknownFields`) records bug-bounty
resolutions with optional `pattern_ids` (`pb-*` / `sb-*`) or auto-enrichment
from a completed `audit-*` job (`job_id` + `finding_id` or `finding_index`).

### Honest Mapping to Outcome Bank v1 Schema

| Bounty disposition | Stored `outcome` | Effect on `acceptance_rate` |
| --- | --- | --- |
| `resolved` | `fixed` | Positive (`decided`) |
| `duplicate` | `ignored` | Neutral (excluded from `decided_total` so valid duplicates are not penalized as false positives) |
| `rejected` | `rejected` | Negative (`decided`) |
| `false_positive` | `false_positive` | Negative (`decided`) |

- Stored records carry `source: "bounty"` and support `language: "PHP"` in
  addition to all existing Veriforge languages.
- Source code, diffs, file paths, and finding text are never persisted.
- Public stats (`GET /v1/open/outcome-stats` and `GET /v1/open/bank-stats`)
  expose aggregate counts only (`by_source.bounty`, `by_outcome`, `by_category`,
  `by_language`).

## Read-Only Pre-Submit Advisory Dedupe (`POST /v1/audits/dedupe`)

`POST /v1/audits/dedupe` (authenticated, read-only) checks a candidate finding
against public advisories and CVEs via `https://api.osv.dev/v1/query` before
manual triage.

- **Supported ecosystems** (matching PR #233's OSV expansion plus WordPress):
  `npm`, `PyPI`, `Go`, `crates.io`, `Maven`, `Packagist`, `NuGet`, `RubyGems`,
  and `WordPress` (checked via Packagist `wpackagist-plugin/<slug>` or
  explicit `vendor/package`).
- **Scoring & signals**: scores returned advisories using affected-version
  match, exact CWE match (`CWE-<digits>`), and title/keyword token overlap,
  reporting `likely_duplicate` (`true` when top score >= `0.45`), `confidence`
  (`high` / `medium` / `low` / `none`), and up to 20 matching advisories with
  CVE/GHSA aliases and `https://osv.dev/vulnerability/<id>` links.
- **Fail-closed on OSV error**: if `api.osv.dev` is unreachable or returns a
  non-200 status, the endpoint returns HTTP `503 osv_unavailable` rather than
  falsely claiming zero duplicates.
- **Contracts**:
  - [`contracts/advisory-dedupe-request.schema.json`](../contracts/advisory-dedupe-request.schema.json)
  - [`contracts/advisory-dedupe-result.schema.json`](../contracts/advisory-dedupe-result.schema.json)
  - [`contracts/outcome-record.schema.json`](../contracts/outcome-record.schema.json)

## Honest Limitations

- OSV.dev aggregates public open-source advisories (GHSA, NVD/CVE, PySEC, GO,
  RUSTSEC, Packagist, etc.), but private program queues, embargoed disclosures,
  and WordPress plugins not mirrored in OSV/Packagist may not appear. Always
  verify against vendor advisories and program-specific disclosure logs before
  filing any report manually.
