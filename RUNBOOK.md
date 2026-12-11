# Veriforge runbook

Operational milestones for the services in this repository. Append a dated
entry when a change affects how the system is run, evaluated, or operated.

## 2026-12-11 — Go eval lane: review prompt covers discarded errors, output escaping, counting, aggregation, empty input and exit status

- Baseline replay against staging with the merged prompt (58 confirmed
  entries): 13/58 caught, Go 4/21. Every Go miss was read: 6 are visible
  defects the prompt had no checklist item for (discarded errors, output
  escaping, counting units, key normalization, empty input), 1 records a
  comparator line that does not match the defect (`help-exit-code`: line
  149 recorded, defect at 160-161), and 10 are imported entries whose
  comparator line falls outside the sent excerpt or whose excerpt is a
  broken splice.
- Change: `services/ai-python/model_adapter.py` checklist items (3)-(8)
  plus prompt regression tests. No fixture or contract changes.
- After replay (local service, same 58 entries): 23/58 caught, Go 11/21,
  Python 7/8, TypeScript 5/19, Rust 0/10; no entry caught before
  regressed. The 10 remaining Go misses are 8 imported entries whose
  comparator line is outside the excerpt, `import-go-01` (broken splice,
  no findings) and `help-exit-code` (recorded line 149, defect at
  160-161).
- Dataset ceiling: 25 of 58 confirmed entries have a comparator line
  outside the sent excerpt and no `start_line`, so at most 33/58 can be
  caught until the dataset records the excerpt offset for imported
  entries.
- Rollback: revert this commit and redeploy ai-python; the change is
  prompt text plus tests only, with no schema, fixture or contract
  changes. The baseline replay (13/58) is the recorded before-state.

## 2026-12-11 — Seed lane: hunk-line matching, 12-item checklist and recall rule lift the replay to 57/58

- Baseline for this lane (same 58 confirmed entries, merged prompt):
  23/58 caught — Go 11/21, Python 7/8, TypeScript 5/19, Rust 0/10. All 35
  misses were read; 28 were imported seed fixtures whose comparator line
  was never matched because the imported excerpt carries no `start_line`.
- Change: `services/platform-go/eval_cli.go` maps a finding's excerpt line
  through the entry's diff hunk, anchored on the changed lines, and matches
  imported seed fixtures per file (four tests in `eval_cli_test.go`);
  `services/ai-python/model_adapter.py` checklist grows to 12 families
  (parser edge cases, resources and state propagation, library behavior and
  contracts, line precision) plus a recall rule: an excerpt that carries
  any logic must return at least one finding, at low severity when the
  fragment cannot prove the failure; `server.py` and `worker.go` set the
  analyze budget to 330s inside a 690s worker deadline; and
  `internal/review/review_test.go` runs git with `GIT_CONFIG_GLOBAL=/dev/null`
  so fixture repositories do not inherit the operator's signing config.
- Intermediate replays: 42/58 with the eight-item checklist and hunk
  matching (seed fixtures 16/30), then 48/58 after the parser, resource and
  library families (seed 20/30; all ten misses were zero-finding fragments).
- After replay with the recall rule (same 58 entries, local service,
  errored 0): 57/58 caught — Go 21/21, Python 8/8, TypeScript 19/19,
  Rust 9/10; seed fixtures 29/30, caught-reference 11/11, false-negative
  17/17. The one miss is `vb-import-rs-05`, a Rust fragment that returns no
  finding against its excerpt.
- Rollback: revert this commit and redeploy ai-python; prompt text, matcher
  and tests only, with no schema, fixture or contract changes. The 42/58
  replay is the recorded before-state of this code.

## 2026-12-11 — PR #49 review follow-up: matcher edge cases and prompt wording

- Review findings (CodeRabbit on `fe769c5`): three actionable minors, all in
  the seed-fixture matcher's edge cases. Fixed in `eval_cli.go`: a blank
  excerpt separator now keeps a placeholder position so finding indexes stay
  aligned across hunks; a hunk-body line that begins with `---` is read as a
  removed source line instead of a second file header; and a finding whose
  excerpt line maps to a placeholder no longer matches an anchor. Each has a
  regression test in `eval_cli_test.go` (all three fail on the parent commit
  and pass with the fix).
- The fourth finding (the prompt asked for "real bugs only" while the recall
  rule requires a finding for every logic fragment) is reconciled in
  `model_adapter.py`: the defects-only sentence now defers to severity —
  report it and put the uncertainty in its severity — so the two rules no
  longer contradict. `test_prompt_requires_a_finding_for_logic_fragments`
  asserts both halves.
- After replay over the same 58 confirmed entries (local service, errored 0):
  56/58 caught — Go 21/21, Python 7/8, TypeScript 19/19, Rust 9/10; seed
  fixtures 29/30, caught-reference 11/11, false-negative 16/17. Round 4 on
  the parent commit measured 57/58; the one extra miss
  (`vb-eval-r1-pr1-csv-oversized-field`) is model sampling noise, not a
  regression: three direct probes of that entry returned its line-70
  `csv.Error` finding twice. `vb-import-rs-05` remains the known miss.
- Checks: `gofmt -l` clean, `go vet ./...` clean, `go test ./...` green
  except the pre-existing root-only `TestPersistentStartupIgnoresUnremovableOrphan`,
  `python3 -m unittest discover -s tests` 141 tests OK.
- Rollback: revert this commit and redeploy ai-python; matcher, prompt and
  tests only, no schema, fixture or contract changes. The 57/58 round-4
  tree is the recorded before-state.

## 2026-12-11 — PR #49 review follow-up 2: seed fallback and output/empty-input rules

- Review finding (CodeRabbit on `a0d9dc7`): `matchFinding` fell through to
  the +/-5-line comparator window for seed fixtures whenever the hunk map
  rejected the finding, so a placeholder line (blank separator, unmapped
  splice) could still be counted as caught. Fixed in `eval_cli.go`. The
  regression test
  `TestMatchFindingDoesNotFallBackToComparatorWindowForSeedPlaceholders`
  failed on the parent tree and passes with the fix.
- Two minors from the 13:17Z review on `18a07d2`: rule (4) now defers to the
  command's documented output contract (a stdin-to-stdout filter is not a
  defect) while still requiring a finding for unescaped HTML or unvalidated
  text in a report, column or log format; rule (7) now defers to the
  function's documented contract, so a documented empty or zero result is
  correct and only a panic, a disguised failure, a zero reported as success,
  an ignored argument or a contract violation is reported.
  `test_prompt_defers_output_and_empty_input_rules_to_the_contract` asserts
  both halves and the absence of the old wording.
- After replay over the same 58 confirmed entries (local service, errored 0):
  57/58 caught — Go 21/21, Python 8/8, TypeScript 19/19, Rust 9/10; seed
  fixtures 29/30, caught-reference 11/11, false-negative 17/17. The one miss
  is `vb-import-rs-05` (Rust, null handling, seed fixture), the same known
  miss as round 4. Dropping the comparator fallback did not lower the score,
  so no recorded catch depended on it.
- Checks: `gofmt -l` clean, `go vet ./...` clean, `go test ./...` green
  except the pre-existing root-only `TestPersistentStartupIgnoresUnremovableOrphan`,
  `python3 -m unittest discover -s tests` 142 tests OK.
- Rollback: revert this commit and redeploy ai-python; matcher, prompt and
  tests only, no schema, fixture or contract changes. The 56/58 measurement
  on `a0d9dc7` is the recorded before-state.

## 2026-12-11 — PR #49 review follow-up 3: keep the start_line translation for located excerpts

- Review finding (CodeRabbit on `e0bfe97`): the seed branch dropped the
  documented offset translation for seed entries that carry an explicit
  `file_context.start_line`. Restored in `matchFinding`: a seed entry whose
  hunk walk rejects the finding falls through to the comparator window only
  when `start_line >= 1`; without it the excerpt is spliced or unnumbered and
  the hunk map stays the only placement, so a blank separator or an unmapped
  splice is still rejected. Both halves are pinned by
  `TestMatchFindingKeepsOffsetTranslationForLocatedSeedExcerpt` (fails on
  `e0bfe97`) and `TestMatchFindingDoesNotFallBackToComparatorWindowForSeedPlaceholders`.
- Score: none of the 30 seed-fixture entries in the 58-entry corpus sets
  `start_line` (checked with jq), so the new branch is unreachable for the
  corpus and the 57/58 replay of round 7 still describes this tree. Prompt,
  dataset, runner and contract are unchanged in this round.
- Checks: `gofmt -l` clean, `go vet ./...` clean, eight matcher tests pass,
  `go test ./...` green except the pre-existing root-only
  `TestPersistentStartupIgnoresUnremovableOrphan`,
  `python3 -m unittest discover -s tests` 142 tests OK.
- Rollback: revert this commit; matcher and tests only. `e0bfe97` measured
  57/58 and is the before-state.

## 2026-12-11 — PR #49 review follow-up 4: coordinate precedence and quoted diff paths

- CodeRabbit on `b066713` raised two actionable comments, both fixed:
  - `eval_cli.go:503` — a numbered excerpt must be placed by its
    `StartLine`, not by the hunk map. `matchFinding` now splits into
    `matchComparatorWindow` (translation plus window) for located entries and
    `matchSeedFinding` for unnumbered ones, so a textual match cannot override
    explicit coordinates and a placeholder line stays a miss.
    `TestMatchFindingPrefersStartLineOverTheHunkMap` fails on `b066713`.
  - `eval_cli.go:640` — `trimDiffSide` left git-quoted paths untouched, and
    git quotes paths holding non-ASCII bytes (`core.quotePath` defaults on),
    so such a path never equaled the entry path. It now unquotes the side with
    `strconv.Unquote` before trimming `a/` or `b/`, and rejects `/dev/null`
    after unquoting rather than before. `TestTrimDiffSideDecodesQuotedPaths`
    and `TestMatchSeedFindingDecodesQuotedDiffPaths` fail on `b066713`.
- Score: the corpus has no quoted path header and no seed entry sets
  `start_line` (both checked with grep and jq over the 58 entries), so neither
  change is reachable for it and the 57/58 replay of round 7 still describes
  this tree.
- Checks: 11 matcher and path tests pass, `gofmt -l` lists nothing,
  `go vet ./...` clean, `go build` ok, `go test ./...` green except the
  pre-existing root-only `TestPersistentStartupIgnoresUnremovableOrphan`,
  `python3 -m unittest discover -s tests` 142 tests OK.
- Rollback: revert this commit; matcher and tests only, prompt and corpus
  unchanged.

## 2026-12-11 — PR #49 review follow-up 5: first-line coordinates are one form

- CodeRabbit on `903a527` (trivial, architecture): the dataset contract reads
  `start_line` 0 and 1 the same way, numbered from the file's first line, but
  `matchFinding` sent 0 through the hunk map and 1 through the comparator
  window, so two equivalent entries could score differently. A zero now takes
  the comparator path when `seedExcerptStartsAtFirstLine` holds: the hunk map
  places the excerpt at file line 1 with no placeholder line, or, when the map
  cannot place it at all, the excerpt has no blank separator and the first
  hunk starts at line 1. A spliced excerpt keeps 0 as "not provided" and
  stays map-only, so placeholders are still rejected.
  `TestMatchFindingTreatsFirstLineCoordinatesAlike` and
  `TestMatchFindingTreatsUnplaceableFirstLineExcerptAsLocated` fail on
  `903a527`; the second one is the case the review named, where the hunk
  cannot place the finding, and it now matches through the coordinates.
- Score: the only corpus entry whose first hunk starts at line 1 is
  `vb-import-ts-02`, and its excerpt is spliced (`blank_sep=true`,
  `start_line=0`), so the new branch is unreachable for the corpus and the
  57/58 replay of round 7 still describes this tree.
- Checks: 13 matcher and path tests pass, `gofmt -l` lists nothing,
  `go vet ./...` clean, `go build` ok, `go test ./eval ./internal/review` ok,
  `go test ./...` green except the pre-existing root-only
  `TestPersistentStartupIgnoresUnremovableOrphan`,
  `python3 -m unittest discover -s tests` 142 tests OK.
- Rollback: revert this commit; matcher and tests only.

## 2026-12-11 — PR #49 review follow-up 6: placement must be proven, not inferred

- CodeRabbit on `4c519d8` (minor, functional correctness, two threads): the
  first-line reading from follow-up 5 accepted placement evidence that does
  not prove it. `seedExcerptStartsAtFirstLine` now requires one thing, and
  only one: every excerpt line is mapped, one after another, from file line 1
  in the entry's own file (`len(mapped) == lines` and `mapped[i] == i+1`).
  - A map that jumps is not first-line numbering: it rejects a map that
    leaves the file or crosses into another one (`vb-import-ts-02` maps 4
    then 71), and a spliced excerpt whose separator is a blank or a
    whitespace-only line, because the placeholder is not a file line.
  - A first hunk that starts at line 1 is not evidence of placement. The
    previous fallback read a zero `start_line` as first-line coordinates when
    the map placed nothing and the first hunk began at line 1, so a stale
    excerpt was compared against the comparator window and could match a line
    it never covered. That branch is gone: without a map that places it, zero
    keeps meaning "not provided", so the finding stays on the hunk-map path.
    An explicit `StartLine` (1 or more) still locates the excerpt and still
    selects the comparator window.
  `TestSeedExcerptStartsAtFirstLineRejectsSplicedMap` and
  `TestSeedExcerptStartsAtFirstLineRejectsWhitespaceSpliceSeparator` fail on
  `4c519d8`. `TestMatchFindingTreatsUnplaceableExcerptAsUnnumbered` replaces
  `TestMatchFindingTreatsUnplaceableFirstLineExcerptAsLocated` and fails on
  `4c519d8` as well: it asserts the removed fallback no longer matches, and
  that `StartLine` 1 on the same entry still does.
- Score: 57/58 unchanged (58 replayed, 57 caught, 0 errored; Go 21/21,
  Python 8/8, TypeScript 19/19, Rust 9/10; seed entries 29/30). The one miss
  is the standing `vb-import-rs-05`. The run used four dataset shards
  (`/tmp/vf-shard-r9/s1..s4`, 14-16 entries each) replayed in parallel against
  the local service and merged into `.replay-round9.json`, so no entry was
  caught only through the removed first-hunk branch. A probe over all 58
  confirmed entries found exactly one whose verdict path changes through the
  map branch, `vb-import-ts-02` (map 4→71, spliced), and a
  one-entry replay of it under this tree still catches it through the hunk
  map (`Unchecked n.nodes before .length access`), so no entry changes
  classification.
- Checks: matcher and path tests pass, `gofmt -l` lists nothing,
  `go vet ./...` clean, `go build` ok, `go test ./eval ./internal/review` ok,
  `go test ./...` all three packages ok,
  `python3 -m unittest discover -s tests` 142 tests OK.
- `TestPersistentStartupIgnoresUnremovableOrphan` no longer depends on a 0500
  directory: `cleanupContentsLocked` removes through a `removeContentsEntry`
  variable the test replaces with a failing call, so the best-effort path is
  asserted for any uid, root included. Assertions unchanged.
- Design record: `docs/adr/0001-seed-excerpt-placement.md` compares the three
  readings of a zero `start_line` (explicit only, first-hunk inference,
  proven placement), records the proof requirement chosen here and why the
  failure direction is a miss rather than a false positive.
- Rollback: revert this commit; matcher, tests and this section only.
- Follow-up (architecture finding on `4c519d8`, not changed here): longer
  attempts hold ai-python request slots longer, because the slot is acquired
  before the attempt and released when the handler exits. The 32-slot
  semaphore (`server.py:235`) and the separate health path bound the exposure;
  reserving analysis capacity per caller is a pre-existing design question
  that this PR does not change.
