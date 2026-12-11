# Seed-lane catch rate

The bug bank's seed fixtures are the imported half of the dataset: 30 entries
taken from fix commits in public Go, Rust and TypeScript repositories. Before
this change the pipeline caught none of them. This note records why, what
changed, and how to reproduce the measurement.

## What the seed fixtures look like

A seed entry stores the pre-fix side of a fix commit, not a file window:

- `file_context.excerpt` is the concatenation of the old side of **every
  hunk** in the commit. Lines are not contiguous: the excerpt jumps from one
  hunk to the next, and a function signature or block can be cut at a hunk
  boundary.
- `file_context.start_line` is unset (0), while `comparator_finding.line` is
  the **first hunk's start line in the original file**.
- `diff_hunk` keeps the hunks, so the mapping from an excerpt line to a file
  line is recoverable from the entry itself.

The replay used to translate a finding's excerpt line through `start_line`
only. For a seed entry that meant comparing an excerpt position (1..n) with a
file line (often in the hundreds), so no finding could ever match: the lane
was unmeasurable, not just missed.

## Changes

1. **Replay matching for seed fixtures** (`services/platform-go/eval_cli.go`).
   For `kind: seed-fixture` entries the replay now rebuilds the excerpt-to-file
   map from `diff_hunk` and counts a finding when the line it names maps within
   the usual window of a line the fix commit changed (a removed line, or the
   insertion point of an added one). Alignment stops at the first line that
   does not match the excerpt, so a truncated hunk cannot produce a wrong map.
   Every other entry kind keeps the recorded-line rule unchanged. The rule is
   documented in `services/platform-go/eval/README.md`.

2. **Review checklist** (`services/ai-python/model_adapter.py`). The system
   prompt listed two checks (path traversal, BOM). On a fragment with neither,
   the model answered `{"findings": []}` and moved on, which is what 20 of the
   30 seed fixtures hit. The prompt now works a nine-point checklist (error
   handling, input and memory safety, arithmetic and bounds, resources,
   concurrency, trust boundaries, encoding, parsing, library behavior, CLI
   semantics), states that an excerpt may be a fragment whose elided lines are
   not shown, and asks for low-severity findings when a line looks wrong but
   the reviewer is not certain, because a missed suspicion is the costly
   failure mode.

## Measurement

The replay is noisy run to run: the same code has scored 7/58 and 11/58 on
different days, and the model's own sampling adds variance. Numbers below are
from runs of the full dataset in this working tree.

| Run | Prompt | Matcher | Caught |
| --- | --- | --- | --- |
| Baseline (staging, unmodified tree) | two-check list | recorded line | 14/58 |
| Baseline reproduced in this tree | two-check list | recorded line | 15/58 |
| This branch | nine-point checklist | recorded line | 24/58 |
| This branch | nine-point checklist | seed hunk anchors | 49/58 |
| This branch, 300s model budget | nine-point checklist | seed hunk anchors | 52/58 |

The last row is the branch as shipped. Per language: Go 19/21, Python 7/8,
Rust 8/10, TypeScript 18/19; per kind: caught-reference 10/11,
false-negative 15/17, seed-fixture 27/30. All six remaining misses were also
missed at baseline, so no entry that used to be caught was lost.

Two changes account for the gain. The prompt alone (row 3, old matcher) moves
15 to 24; the seed hunk anchoring then credits findings on 27 of 30 seed
fixtures instead of 2. The last row also raises the model budget from 120s to
300s: four whole-file excerpts took 175-240s and the old socket timeout
returned no findings at all. The pipeline budget now follows the adapter
timeout, because the guard refuses attempts whose socket timeout exceeds it.

## Reproducing

```
# serve the branch's pipeline locally
cd services/ai-python
VERIFORGE_AI_MODEL_API_KEY=... VERIFORGE_AI_MODEL_BASE_URL=... \
  VERIFORGE_AI_PORT=8090 python3 server.py

# score it
cd services/platform-go
go run . replay --analyze-url http://127.0.0.1:8090/v1/analyze --out /tmp/replay.json
```

## Follow-ups

- The seed excerpts are spliced fragments; several carry no visible evidence
  of the recorded defect (for example an internal package reference that a
  later commit exported). Those entries measure luck, not review quality, and
  should be re-imported with a contiguous excerpt around the changed lines.
- Entries whose excerpt is cut mid-signature invite findings about the cut
  itself. The checklist asks the reviewer not to report elisions, but a
  contiguous excerpt would remove the temptation.
