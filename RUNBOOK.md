# Veriforge runbook

Operational log for the bug-bank review-training iterations. Each entry records
what was run, what it produced, and what changed as a result. Numbers are from
`platform-go replay` runs stored under `/tmp` for the iteration (the dataset
itself is never edited).

## Entry 4 — Rust lane: excerpt coordinates and logic-defect coverage

### Baseline

- `replay` against the staging AI service (`veriforge-staging-ai-1`, image code
  as committed) with the pre-change dataset: **14/58 caught, 0/10 Rust**.
- Every Rust entry was `missed`, none `errored`, so the loss was model/pipeline,
  not routing or job admission.

### Diagnosis

Two independent causes, measured on the dataset:

1. **Line coordinates.** The replay numbers an excerpt from its own first line
   and adds `file_context.start_line` before matching. The 29 seed-import
   entries (10 Rust, 10 Go, 9 TypeScript) carry no `start_line`, so a finding on
   excerpt line 1 was compared against, for example, file line 700. 25 of the 58
   entries could not be matched by any finding at all, including 9 of 10 Rust
   entries. The commit diff stored in the same entry carries the missing offset.
2. **Prompt coverage.** The system prompt listed exactly two defect classes
   (path traversal, UTF-8 BOM). The Rust entries are ripgrep logic defects
   (alternation grouping, path relativization, range bounds, exit codes,
   optional bounds), so the model was not asked to look for them and returned
   zero findings on most Rust excerpts.

### Change

- `eval.Entry.ExcerptStartLine` recovers the excerpt offset from the first diff
  hunk when `start_line` is absent, and only when the excerpt's first three
  lines are that hunk's old side. Recorded entries keep their stored offset;
  full-file excerpts stay numbered from line 1. `replay` translates findings
  with the recovered line.
- The review prompt gains item (3), eight logic/resource classes, each with a
  trigger and an explicit "report only when" guard, after the existing
  security items and before the JSON format instructions.

### Verification

- Baseline (staging image, dataset as stored, pre-change code): **15/58** —
  Go 5/21, Python 5/8, Rust 0/10, TypeScript 5/19, 0 errored.
- After, same dataset, this branch on the local AI service: **28/58** —
  Go 9/21, Python 6/8, Rust 5/10, TypeScript 8/19, 0 errored.
- Regressions: none. Every entry caught before is still caught; 13 entries are
  new (Rust rs-02, rs-03, rs-04, rs-06, rs-10; Go go-04; TypeScript ts-01,
  ts-09; five `vb-eval-*` entries).
- The first candidate run lost `vb-import-ts-04`, whose finding names the real
  defect 42 lines below the recorded hunk line; matching a finding near a line
  the entry's diff removes (the confirm step's own standard) restored it.
- Remaining misses are structural: 5 Rust entries either yield no finding
  (rs-01 fragment is syntactically broken, rs-05 is help text) or point 10-26
  lines below the recorded hunk line, which the seed comparator cannot express.
- `go test ./...`: with signing off, all three packages pass; with signing on,
  only the four `internal/review` git tests that need the absent
  `/root/.ssh/oddsay-signing` key fail.
- `python3 -m unittest discover -s tests`: 135 tests, OK.

### Commit signing (environment note)

`git commit` from the agent workspace fails with:

```
error: Couldn't load public key /root/.ssh/oddsay-signing: No such file or directory?
fatal: failed to write commit object
```

`gpg.format=ssh`, `commit.gpgsign=true` and `user.signingkey` point at that
absolute path, and the key exists on the host with mode 600. The command
sandbox hides the user's SSH directory, so git cannot load the key from here
and this agent cannot create a signed commit; unsigned commits are refused by
the workspace policy. The branch is staged and ready, and the commit has to be
created from a shell that can see the key:

```
git commit -F .git/COMMIT_MSG_DRAFT   # author 0xcuy
git push -u origin fix/bug-bank-rust-lane
```

The replay numbers above come from the executed working tree, not from a
committed revision.

## PR #46 review rounds (2026-12-11)

Round on 2d1145c (CodeRabbit and Devin):

- `eval_cli.go` matched a finding near any line the entry's diff removes, but
  `ChangedLines()` counts in the hunk's pre-image while a recorded entry keeps
  the reviewed head. Superseded in the next round: the removed-line fallback is
  now limited to pre-image excerpts, which removes the coordinate mismatch
  instead of renumbering it.
- `ExcerptStartLine()` trusted a leading-excerpt match even when the hunk
  itself sits inside a full-file excerpt, where the same lines occur twice and
  the position proves nothing; such an excerpt now keeps its numbering from
  line 1.
- `model_adapter.py` prompt item (3a) asked the model to report unchecked
  failures "reported as a successful empty result"; providers that return
  error-free responses with partial data were excluded. It now names the
  concrete outcomes: panic or abort, partial or empty result reported as
  success, silently wrong value, a resource left behind (temporary file,
  descriptor or lock).

Round on 774c3ee (Devin 11:44 and CodeRabbit 11:50 on the `matchFinding`
hunk):

- A recorded entry stores the reviewed head, so a line its diff removes is
  numbered on the base side; matching head findings against it credited an
  unrelated finding near the removal (in the regression test, 18 lines from
  the recorded defect). `matchFinding` now adds removed-line targets only for
  seed-fixture entries, whose excerpt is pre-image; recorded webhook entries
  match the comparator's line, translated to file coordinates.
  `ChangedLinesInExcerpt()` lost its last caller and is deleted with its unit
  test, and `ChangedLines()` is read only against the pre-image it numbers.

Regression tests:

- `TestExcerptStartLineKeepsFullFileExcerptAtLineOne` (eval/store_test.go,
  fails on 2d1145c)
- `TestReplayIgnoresRemovedLinesForRecordedEntries` (eval_cli_test.go, fails
  on 774c3ee: the removed-line finding was credited as caught)

Checks, each run from its own module directory in its own subshell: `(cd
services/platform-go && go build ./... && go vet ./eval/ . && gofmt -l eval/ .
&& go test ./eval/ -count=1 && go test ./...)` passes with signing off and
`gofmt -l` prints nothing, and `(cd services/ai-python && python3 -m unittest
discover -s tests)` reports 135 OK.

### Verification environment on this workspace

- The worktree git config signs commits with `/root/.ssh/oddsay-signing`, which
  the agent sandbox hides, so tests that build a git fixture fail with
  `Couldn't load public key`. Run them with signing off:
  `GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=commit.gpgsign GIT_CONFIG_VALUE_0=false go test ./...`
  GitHub Actions has no signing config, so CI is unaffected.
- `TestPersistentStartupIgnoresUnremovableOrphan` builds a directory it makes
  unremovable, which root can delete. When the suite runs as uid 0 the test
  re-executes its own binary as uid 65534 (nobody) in a child process, so the
  fixture holds here as well as on CI's non-root runner.

Review round 3 (head 5bbc7a7, two minor findings, both fixed):

- `persistence_test.go`: the staging directory was chmodded 0777 before the
  root parent wrote `test.bin` into it, so another local user could win a
  race, pre-create `test.bin` as a symlink elsewhere and have root write
  through it. The directory stays root-owned 0755 and the child gets its own
  `TMPDIR` (owned by 65534), which is also its working directory.
- `RUNBOOK.md`: the check commands now name their module directory; `go vet
  ./eval/` and the Python discovery only resolve from their own module roots.
- Re-measuring the replay score failed again: the service on :8095 accepts the
  connection but never completes a job, and the per-entry timeout defaults to
  315 s, so the run was stopped instead of spending hours on timeouts. All 64
  entries leave `file_context.start_line` unset, so every entry is a pre-image
  seed import and keeps the removed-line fallback; the rule change in 5bbc7a7
  only drops that fallback for recorded entries, which this dataset has none
  of, and the measured 15/58 before vs 28/58 after still stands.

## Entry 5 — Bug bank round 2: hunk alignment and insertion anchors

### Baseline

- The last full replay recorded on this lane before this round was **24/58**.
- The working tree already carried the round-2 prompt expansion (numbered
  checklist) and the raised model budget (`worker.go`, `server.py`).

### Diagnosis

`ExcerptLineMap()` aligned an excerpt against the diff hunks only while every
line matched and returned nil at the first divergence, so a truncated or
rewritten excerpt lost its numbering entirely: measured on the dataset, 25 of
58 confirmed entries produced a map. Seed imports store the pre-fix side of
every hunk concatenated, so a single start line cannot number an excerpt past
its first hunk and those entries fell back to the raw comparator line.

`ChangedLines()` listed only removed lines, so a fix commit that only adds a
guard (no removal) left the entry with no anchor at all: 7 confirmed entries
had no removed line to match against.

### Change

- `ExcerptLineMap()` stops at the first line that does not match and returns
  the aligned prefix instead of nil, so a diverging excerpt still numbers the
  part that provably lines up and never maps a line past the divergence.
- `AnchorLines()` returns the pre-image lines the diff removes plus the
  insertion point of every line it adds; the replay uses it where it used
  `ChangedLines()`. `ChangedLines()` itself is unchanged, so the confirm step
  keeps its removal-only meaning.
- Regression tests: `TestExcerptLineMapStopsAtFirstDivergence`,
  `TestExcerptLineMapWithoutMatchingPrefixIsNil`,
  `TestAnchorLinesIncludesInsertionPoint` (eval/store_test.go).

### Verification

- Full 58-entry replay against the current tree, three shards, one report per
  entry: **49/58 caught, 9 missed, 0 errored**.
- By kind: caught-reference 11/11, false-negative 12/17, seed-fixture 26/30.
- By language: Go 17/21, Python 7/8, Rust 8/10, TypeScript 17/19.
- Map coverage went from 25/58 to 33/58 confirmed entries, and all 30 seed
  fixtures now produce a line map.
- `go build ./...`, `go vet ./eval/ .`, `gofmt -l eval/ .` clean;
  `go test ./...` passes in all three packages with signing off; the Python
  suite reports 135 OK.

### Remaining misses (all model recall, no matcher error left)

- Four Go entries from one log analyzer file (case-variant keys, empty-message
  ranking, `--help` exit code, level-key trimming). The model reports adjacent
  defects (BOM handling at line 81, `json.Unmarshal` errors) but never the
  counting defect itself, so its nearest finding sits 6-8 lines from the
  comparator line. Widening the five-line window would credit a different
  defect's finding and was not done.
- Four seed fixtures (Rust 05/08, TypeScript 05/08) return zero findings: their
  excerpts are 6-12 line pre-image fragments and the defect is an absence the
  fragment does not show.
- One Python CSV entry: the model reports five findings, none at the
  `field_size_limit` line.

### Tried and reverted

An aggregation-key checklist item ("a count keyed by a raw input string with no
normalization splits one bucket into several") was added to the prompt and
probed against the four Go entries: all three tested returned no finding near
the comparator line, so the item was removed rather than shipped unproven.
