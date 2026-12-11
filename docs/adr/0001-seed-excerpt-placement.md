# ADR 0001 — Placing seed excerpts in the eval replay matcher

- Status: accepted, 2026-12-11 (PR #49 review follow-up)
- Applies to: `services/platform-go/eval_cli.go`, seed-fixture matching in
  `./vf-replay`

## Context

The replay matches a model finding against a confirmed comparator. For
seed-fixture entries the comparator is an excerpt of a file, and imported
excerpts carry no `file_context.start_line`
(`contracts/eval-dataset-entry.schema.json`). The hunk map translates a
finding's excerpt-relative line to a file line through the entry's diff.

The dataset contract defines `start_line` 0 and 1 the same way: numbered from
the file's first line. A zero therefore has two readings for a seed entry —
"first line" or "not provided" — and the matcher must decide from evidence.
Getting this wrong is not cosmetic: a wrong reading matches a finding to a
line the excerpt never covered, which counts a stale excerpt as caught.

## Options

| Option | What it accepts | Cost |
|:---|:---|:---|
| A. Coordinates only when explicit | `start_line` ≥ 1 routes to the comparator window; every unnumbered excerpt goes through the hunk map | Safe, but an entry whose hunk cannot place a truncated excerpt can never match |
| B. Infer from the first hunk | Map places nothing, excerpt has no splice separator, first hunk starts at line 1 → treat as first-line coordinates | Gains recall on truncated excerpts; accepts stale excerpts on shape alone — review finding on `4c519d8` |
| C. Proven placement (chosen) | Zero means first line only when the map places **every** excerpt line consecutively from file line 1 in the entry's own file; an explicit `start_line` ≥ 1 still selects the comparator window | One judgement call per excerpt, all evidence derived from the diff |

## Decision

Option C. Placement must be proven by the map or stated by the entry; shape
and a hunk header are not placement evidence. An excerpt the map cannot place
keeps `start_line` 0 meaning "not provided", so the finding stays on the
hunk-map path.

## Consequences

- A spliced excerpt (separator line, or a map that jumps, e.g. 4 then 71) and
  an excerpt the map cannot align are never compared against the comparator
  window.
- An entry that is genuinely numbered from line 1 but whose excerpt no longer
  matches its diff will miss. That is the intended failure direction: a
  false negative is visible in the replay score; a false positive silently
  inflates it.
- `TestSeedExcerptStartsAtFirstLineRejectsSplicedMap`,
  `TestSeedExcerptStartsAtFirstLineRejectsWhitespaceSpliceSeparator` and
  `TestMatchFindingTreatsUnplaceableExcerptAsUnnumbered` pin the rule and fail
  on `4c519d8`.

## Delivery and rollback

1. Matcher change and tests (one commit).
2. Full 58-entry replay against the local ai-python service to confirm the
   score does not move (`./vf-replay replay`).
3. Rollback: revert the commit; matcher, tests, `.gitignore` and the RUNBOOK
   section only — no schema, dataset or service change is involved.

## Riskiest assumption

That no corpus entry was caught only through the removed first-hunk branch.
The full replay measures this; a drop against the 57/58 baseline means the
branch was load-bearing and the ADR must be revisited.
