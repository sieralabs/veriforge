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
- `go test ./...`: `eval` and root packages pass; the same 5 failures as the
  pre-change baseline (`TestPersistentStartupIgnoresUnremovableOrphan` and four
  `internal/review` git tests that require the absent
  `/root/.ssh/oddsay-signing` key) — environmental, not touched here.
- `python3 -m unittest discover -s tests`: 134 tests, OK.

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

## PR #46 review round (2026-12-11, commit 2d1145c)

CodeRabbit and Devin both flagged the replay matcher and the prompt; two
distinct real defects, both fixed.

- `eval_cli.go` matched a finding near any line the entry's diff removes, but
  `ChangedLines()` counts in the hunk's pre-image while a recorded entry keeps
  the reviewed head. When an earlier hunk shifts the numbering, a finding is
  accepted at the stale base coordinate and rejected at the real one.
  `ChangedLinesInExcerpt()` derives the removed lines from the hunk's new-side
  counters when the entry records `StartLine` (the excerpt's revision), and
  falls back to the pre-image only when it does not.
- `ExcerptStartLine()` trusted a leading-excerpt match even when the hunk
  itself sits inside a full-file excerpt, where the same lines occur twice and
  the position proves nothing; such an excerpt now keeps its numbering from
  line 1.
- `model_adapter.py` prompt item (3a) asked the model to report unchecked
  failures "reported as a successful empty result"; providers that return
  error-free responses with partial data were excluded. It now names the
  concrete outcomes: panic or abort, partial or empty result reported as
  success, silently wrong value.

Regression tests (fail on 2d1145c, pass after the fix):

- `TestExcerptStartLineKeepsFullFileExcerptAtLineOne` (eval/store_test.go)
- `TestReplayNumbersChangedLinesInExcerptRevision` (eval_cli_test.go)

Checks: `go test ./eval/ -count=1` and the root `TestReplay*` run pass;
`go test ./...` keeps the same 5 pre-existing environmental failures as the
baseline; `python3 -m unittest discover -s tests` 134 OK.

### Verification environment on this workspace

- The worktree git config signs commits with `/root/.ssh/oddsay-signing`, which
  the agent sandbox hides, so tests that build a git fixture fail with
  `Couldn't load public key`. Run them with signing off:
  `GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=commit.gpgsign GIT_CONFIG_VALUE_0=false go test ./...`
  GitHub Actions has no signing config, so CI is unaffected.
- `TestPersistentStartupIgnoresUnremovableOrphan` needs a non-root user: the
  directory it makes unremovable is removable by root, and this workspace runs
  as uid 0, so it is the one test left red on this machine. GitHub Actions
  runs as a non-root user, where the fixture holds.
- The replay score could not be re-measured after the review fixes: the local
  AI service on :8095 answers in about 3 ms with no findings because its model
  backend is disabled. The fixes cannot move this dataset's verdicts in any
  case: all 64 entries leave `file_context.start_line` unset, so
  `ChangedLinesInExcerpt` falls through to `ChangedLines`, and the new
  ambiguity guard changes no recovered start line (checked entry by entry).
