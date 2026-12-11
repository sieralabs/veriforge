# Runbook

Operational milestone log for this repository. One line per milestone, newest
last. Format: `YYYY-MM-DD HH:MM WIB — [veriforge] [type] — entry — result.`

2026-12-11 17:50 WIB — [veriforge] [start] — seed-lane catch-rate task started; dataset at /var/lib/veriforge/eval-dataset (58 confirmed + 6 candidates), staging AI serving the unmodified tree — baseline replay 14/58 recorded from the task brief.

2026-12-11 18:05 WIB — [veriforge] [analysis] — baseline suite: ai-python 134 tests OK; platform-go green except TestPersistentStartupIgnoresUnremovableOrphan, which needs a non-root user (it chmods a directory and expects removal to fail) — pre-existing, not touched.

2026-12-11 18:30 WIB — [veriforge] [analysis] — root cause of the 0/30 seed lane: seed excerpts are the concatenated pre-fix side of every hunk of a fix commit with start_line unset, so replay compared excerpt positions with file lines; 20 of 30 seeds also returned zero findings because the prompt only listed two checks — recorded in docs/seed-lane-catch-rate.md.

2026-12-11 18:55 WIB — [veriforge] [fix] — seed fixtures now matched through the diff-hunk line map anchored on changed lines; review checklist expanded to nine defect families with fragment guidance — Go and Python suites rerun green (same pre-existing root-only failure).

2026-12-11 19:45 WIB — [veriforge] [replay] — replay of the 58 confirmed entries on the branch (fixed matcher, nine-point prompt; the documented command skips the 6 candidates, so this is not a 64-entry replay): 52/58 caught (89.7%), seed lane 27/30, caught-reference 10/11, false-negative 15/17; per language Go 19/21, Python 7/8, Rust 8/10, TypeScript 18/19 — all six remaining misses were also baseline misses, so zero regressions.

2026-12-11 19:50 WIB — [veriforge] [fix] — model budget raised to 300s and the pipeline budget derived from it (+30s margin); the old 120s socket/150s pipeline pair returned empty findings for whole-file excerpts of 175-240s and the guard refused attempts above the pipeline budget.

2026-12-11 19:55 WIB — [veriforge] [fix] — PR #48 review round: the worker deadline now matches the model budget (690s = two 330s adapter attempts + 30s headroom, was 315s), and seed hunks carry file identity so a companion file's change cannot credit the recorded path; replay scope wording corrected to the 58 confirmed entries — go test ./... green except the pre-existing root-only failure, ai-python 134 passed.
