# Bug bank: eval dataset, confirm, and replay

This directory documents the bug-bank SYSTEM: the webhook recording path, the
dataset entry format, the confirm step, and the replay command. The dataset
itself (the entry files) is deployment data and lives ONLY on the deployment
host, at `VERIFORGE_EVAL_DATASET_DIR` (default
`/var/lib/veriforge/eval-dataset/`). No dataset entries, real or sanitized,
belong in this repository; tests use tiny synthetic placeholders created by
the test itself.

The replay mechanism reads dataset files as DATA. Entries are never executed,
compiled, or loaded as code — only their source excerpts are sent to the
review pipeline as review input, exactly like any other review job.

## Stage 1 — record (webhook)

`POST /v1/webhooks/github` accepts three additional event types:
`pull_request_review_comment` and `issue_comment` (PR comments only), plus
the existing job events (`pull_request`, `check_run`), which are unchanged.

A comparator comment is recorded as a dataset candidate entry when all of
these hold:

- the comment author is in the configured comparator allowlist
  (`VERIFORGE_EVAL_COMPARATOR_AUTHORS`, default
  `coderabbitai[bot],devin-ai-integration[bot]`);
- the pipeline already produced a report for the comment's head (`pull_request_review_comment`)
  or for the latest reviewed head of that pull request (`issue_comment`) —
  comments on heads Veriforge never reviewed are not false negatives and are
  ignored; a job whose analysis never returned a verdict (failed or
  model-skipped) is not a report either: its empty findings are no baseline
  for a false negative;
- for review comments, no finding in that report covers the same file and
  line; for PR-level issue comments, the report has no findings at all
  (without a file and line, overlap cannot be checked, so a non-empty report
  makes duplication plausible and the comment is skipped).

Signature verification is unchanged and runs before comment routing.
Comment events never enter the review queue and never consume tenant quota;
the repository allowlist still applies. Recording failures return `503`;
GitHub marks such a delivery as failed and does not retry it automatically,
so an operator redelivers it manually from the repository's webhook delivery
settings once the dataset store is available. The same applies when the
dataset is at capacity: recording is capped at
`VERIFORGE_EVAL_DATASET_MAX_ENTRIES` entries (default 10000, `0` disables
the cap), and a comment past the cap returns `503` until entries are
archived or the cap is raised. Ignored comments return `200`;
a recorded comment returns
`202` with the entry id. A redelivery of the same comment is idempotent: entry
ids derive from the comment identity, and an existing entry file is never
duplicated.

Entries are written as one JSON file per entry, named `<entry-id>.json`,
with atomic replace (temp file, fsync, rename, directory fsync). The format
is versioned by `contracts/eval-dataset-entry.schema.json` (currently version
1) and enforced by the same validation in `services/platform-go/eval/entry.go`
plus the contract tests in `tests/test_contracts.py`.

Every entry carries the marker
`"purpose": "eval-fixture-intentionally-buggy"`, an internal `origin` tag
(`webhook` for recorded entries), the diff hunk and file context around the
finding, the initial pipeline report for that head, and the comparator
finding (author, file, line, text). New entries start as `status:
"candidate"`.

The dataset README (on the deployment host, inside the dataset directory)
labels the entries as intentionally-buggy eval fixtures used only to evaluate
the reviewer.

### Volume mount

The platform container must not own the only copy of the dataset.
`docker-compose.staging.yml` mounts the host dataset directory into the
platform service at the same path. The production equivalent is the same
bind mount (or a named volume) plus `VERIFORGE_EVAL_DATASET_DIR` pointing at
the in-container mount path. The platform container runs as UID 10001, so the
host directory must be writable by that user
(`chown -R 10001:10001 /var/lib/veriforge/eval-dataset`).

## Stage 2 — confirm

`confirm` is a CLI subcommand of the platform binary. The Go module is
`services/platform-go` (the repository has no root `go.mod`), so run the
command from that directory:

```
cd services/platform-go
go run . confirm --id <entry-id> [--git-dir <path>] [--reproduced] [--by <identity>] [--dataset <dir>]
```

An entry becomes `confirmed` (with `confirmed_at` and `confirmed_by`) when
either:

- **(a)** a follow-up fix commit on the same line of history touches the
  same file at the recorded line. The check runs against a local git clone:
  `--git-dir` (or `VERIFORGE_EVAL_GIT_DIR`) must contain the entry's
  repository history, including the PR branch. It looks for commits whose
  first-parent history contains the entry's commit (reachable from any
  ref, so open PR branches count; a commit related to the recorded
  revision only through a merge's side branch cannot be translated
  reliably and is skipped) and that change the entry's file with a hunk
  covering the recorded line; intervening commits that shift the line are
  tracked, so a fix at the defect's moved location still confirms and an
  unrelated edit at the old location does not; or
- **(b)** `--reproduced` is passed: the failure was reproduced in a sandbox
  (a manual flag for now).

Unconfirmed entries stay `candidate`. Replay and reporting count confirmed
entries by default; candidates are counted separately (see
`--include-candidates`).

## Stage 3 — classify + replay

Recording classifies every entry by language (from the file extension, or
from the reviewed contents for PR-level comments) and by defect pattern
(inferred from the comparator comment text when no explicit classification
exists). The closed vocabulary is in
`contracts/eval-dataset-entry.schema.json`.

```
cd services/platform-go
go run . replay [--dataset <dir>] [--analyze-url <url>] [--include-candidates] [--out <file>] [--timeout <duration>]
```

Replay reads the dataset from `VERIFORGE_EVAL_DATASET_DIR` (default
`/var/lib/veriforge/eval-dataset/`) and runs the CURRENT pipeline over every
confirmed entry with a file location: it builds the same `ReviewJob` the
worker builds (mode `review`, the entry's buggy excerpt as the contents) and
calls the same worker analyze code path that POSTs to the AI service's
`/v1/analyze` endpoint — the real pipeline, not a mock. Entries without a
usable excerpt (for example PR-level comments) are skipped and listed.

- `--analyze-url` (or `VERIFORGE_AI_ANALYZE_URL`) selects the AI service.
  On the staging droplet the AI container is reachable from the host via its
  container address (find it with
  `docker inspect veriforge-staging-ai-1 | grep IPAddress`), for example
  `--analyze-url http://<ai-container-ip>:8090/v1/analyze`. Running from
  inside the docker network, the default `http://ai:8090/v1/analyze` works.
- The verdict per entry is `caught` when the current pipeline returns a
  finding on the entry's file at (or within a few lines of) the recorded
  defect line, `missed` otherwise, and `error` when the analyze call fails
  or the job never reaches analysis, for example an entry whose excerpt
  fails review job admission (the entry is reported as errored, not
  silently skipped). The pipeline numbers the replayed excerpt from its
  own first line; when the stored excerpt starts mid-file, its
  `start_line` offset translates pipeline finding lines back to file
- Seed fixtures are matched differently because their excerpt is not a file
  window: it is the pre-fix side of every hunk of a fix commit,
  concatenated, and `start_line` is unset while the recorded line is the
  first hunk's start. The replay rebuilds the excerpt-to-file-line map from
  the entry's `diff_hunk` and counts a finding when the line it names maps
  within a few lines of a line the fix commit changed (a removed line, or
  the insertion point of an added one). A finding on that file without a
  line still counts, as for every other entry. A single-hunk excerpt that
  does not align with the walk is numbered from the first diff hunk when it
  provably begins there (see `Entry.ExcerptStartLine`); otherwise it stays
  numbered from line 1.
- The output is a human-readable summary (catch rate by language, by defect
  pattern, by entry kind, overall, plus per-entry verdicts with the matching
  finding) and a machine-readable JSON report (default `replay-report.json`,
  override with `--out`).

Entry kinds: `false-negative` (the pipeline missed it — catching it now is
the improvement signal), `caught-reference` (the pipeline caught it — kept as
a regression guard), and `seed-fixture` (an imported ground-truth defect).

## Canary setup

To feed the bug bank from a canary repository:

1. Install the comparator (for example CodeRabbit) and CI on the canary repo,
   and add Veriforge's webhook in the repository's GitHub settings:
   - Payload URL: the platform webhook endpoint
     `https://<platform-host>/v1/webhooks/github`
   - Content type: `application/json`
   - Secret: set the same value as `VERIFORGE_GITHUB_WEBHOOK_SECRET` on the
     platform deployment
   - Events: `Pull requests` (covers `pull_request`), `Pull request review
     comments` (covers `pull_request_review_comment`; GitHub lists it as a
     separate subscription, so selecting `Pull requests` alone is not
     enough), `Issue comments` (covers `issue_comment`), and `Check runs`
     (optional).
2. Add the canary repository to `VERIFORGE_GITHUB_ALLOWED_REPOSITORIES` and
   keep `VERIFORGE_GITHUB_WEBHOOK_TENANT` configured for job admission.
3. Ensure the dataset volume mount is in place so recorded entries persist.
4. Any repo with the comparator installed can be a canary: a PR opens,
   Veriforge reviews it, the comparator also reviews it, and every
   comparator finding on a Veriforge-passed head flows into the dataset
   automatically as a candidate.

Recording gates on a reviewed report for the head, so the canary's reviews
must carry source. A `pull_request` webhook delivery submits its review job
without source contents, and the standard AI pipeline marks an
empty-contents job as `skipped`; the recorder treats that as no baseline
and acknowledges the comparator comment as ignored, so a webhook-only
canary stays healthy on the outside while recording nothing. Submit the
canary's PR reviews through the authenticated review API (`POST
/v1/reviews`, which carries `contents` with the job) instead:

- Submit under the same tenant as `VERIFORGE_GITHUB_WEBHOOK_TENANT`: the
  recorder matches reports by tenant, so a review submitted under another
  tenant is invisible to comment recording.
- Use the PR's full head SHA as `commit_sha` and the PR number as
  `pull_request`: comment recording looks reports up by the comment's head
  SHA (inline comments) or PR number (PR-level comments), and an
  abbreviated `commit_sha` never matches.
- Start every `contents` item at file line 1 (send the whole file or
  nothing): the pipeline numbers findings relative to the submitted
  excerpt, while the recorder and replay compare them with absolute
  GitHub file lines, so a mid-file excerpt shifts every line and breaks
  both the already-caught check and replay matching.
- Wait until the review completes with a reviewed model status before
  generating the comparator comment: a comment that arrives while the
  review is still queued is ignored and is not reprocessed when the
  review finishes. Redeliver an already-ignored comment from the webhook
  delivery settings after the review completes.

After setup, verify capture by checking that a comparator comment actually
produced a candidate entry file — webhook subscription and event volume
alone do not validate capture.

A tiny first canary repo (one small tool, CI, and the comparator installed)
is a straightforward follow-up; the core record/confirm/replay flow does not
depend on it.

## Production bug-bank retrieval (`production/` and embedded seed)

Pre-model retrieval (`VERIFORGE_BUGBANK_ENABLED=true`; binary/local default
`false`, enabled by default in `docker-compose.staging.yml` and overridable to
`false`) merges the embedded reviewed seed shipped in the platform binary (8142
entries: 2 adjudicated Markdown + 8081 promoted public PR-review patterns + 59 adjudicated bug-report patterns) with
any optional validated entries from
`<VERIFORGE_EVAL_DATASET_DIR>/production/` (or
`VERIFORGE_BUGBANK_PRODUCTION_DIR`), never from the eval-dataset root
(`vb-*.json`) or any measurement/held-out bank.

- Entry schema: `contracts/bug-bank-entry.schema.json` (`version: 1`,
  `id: pb-*`, `bank: "production"`, compressed fields `class`, `trigger`,
  `guard_missing`, `example`, `trap` at ~60–90 tokens each; curated
  entries also carry `category` / `root_cause` / `fix_example` together).
- Offline `provenance` is stored in seed/on-disk metadata only and is never
  serialized into `bug_bank_hints` or LLM prompts.
- Strict isolation: entries without `bank: "production"`, eval fixtures
  (`purpose: "eval-fixture-intentionally-buggy"`, `vb-*` IDs), `held_out: true`
  entries, and held-out measurement PRs (#51–#53) are rejected at both load
  time and retrieval time.
- Local v1 embedding: `services/platform-go/bugbank` uses a deterministic
  384-dim signed hashed n-gram TF vector (L2-normalized) behind the `Embedder`
  interface — **not** a neural embedding model — so retrieval has zero API
  cost and a local neural embedder can swap in later.
- Embedded seed + optional override: the 8142 reviewed seed entries (2 adjudicated
  Markdown + 8081 promoted public PR-review patterns + 59 adjudicated bug-report patterns) ship
  in `services/platform-go/bugbank/seed/` so staging/production does not
  require a populated host directory; when `<VERIFORGE_EVAL_DATASET_DIR>/production/`
  is present, valid on-disk entries are merged and win on ID collision so
  operators can override a seed without rebuilding. Test-only fixtures live
  exclusively in unit/E2E tests and are marked `test-only`.
