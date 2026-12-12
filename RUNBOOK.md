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

2026-12-12 02:15 WIB — [veriforge] [start] — integration lane started in the worktree at .merge from base 65ab03c; lane heads frozen after the 20-minute quiet window at Seed 26980e4 (PR #48, 52/58), TS 0d406a7 (PR #47, 56/58), Rust f0e1d51 (PR #46, 54/58), Go fe769c5 (PR #49, 57/58 self-reported) — lane branches merged in that order.

2026-12-12 02:20 WIB — [veriforge] [merge] — combined merge done: 18 files, 2204 insertions; one unified matcher (seed strict walk, TS run map, Rust ExcerptLineMap anchors) and one unified ten-family review prompt replace the four lane variants; the four prompts' rule sets are all present in the merged prompt.

2026-12-12 02:25 WIB — [veriforge] [analysis] — matcher conflict: Rust's TestReplayTranslatesExcerptStartLine requires recording a hunk-map translation for recorded entries, while the seed and TS tests (TestReplayMapsSeedExcerptLinesThroughDiffHunks, TestReplayLeavesAmbiguousExcerptAtLineOne, TestReplaySeedMapRejectsOneLineCoincidence) assert the opposite verdict on the same fixture shape. All 64 dataset entries store a diff_hunk and none stores start_line, so no recorded-data evidence exists for either side; the gated rule kept is the one behind the 52/58 and 56/58 lane replays, and Rust's two synthetic assertions were updated to the kept policy with the reason recorded in the test.

2026-12-12 02:30 WIB — [veriforge] [check] — merged tree: gofmt clean, go vet clean, go test ./... all packages pass (including the root-only persistence test, repaired by Rust's persistence fix), ai-python 146 passed.

2026-12-12 03:20 WIB — [veriforge] [replay] — combined replay of the 58 confirmed entries in four shards against the merged AI service on 127.0.0.1:8101: 57/58 caught (98.3%); per language Go 21/21, Python 8/8, Rust 9/10, TypeScript 19/19; per kind caught-reference 11/11, false-negative 17/17, seed-fixture 29/30; the only miss (vb-import-rs-05) is unchanged from its lane, so zero regressions versus the best lane.

2026-12-12 13:20 WIB — [veriforge] [merge] — integration branch off main b4ff6d1 (PR #48 already merged) combines the Rust #46, TypeScript #47 and Go #49 rule sets into one matcher and one prompt: explicit or proved start_line and a unique complete placement decide a seed match, the unambiguous strict walk stays authoritative, excerpt lines past a short map are gated on a verified start or a complete placement, recovery accepts a two-line opening hunk at line 1, informational findings no longer count as coverage, and the worker deadline derives from the bounded provider budget — 18 files, no lane rule dropped.

2026-12-12 13:25 WIB — [veriforge] [check] — integration tree: gofmt clean, go vet clean, go test ./... all packages pass (the root-only persistence failure is repaired), ai-python 146 passed, security-rust 87 passed.

2026-12-12 13:30 WIB — [veriforge] [replay] — combined replay of the 58 confirmed entries in four shards against the integration AI service on 127.0.0.1:8111: 56/58 caught (96.6%); Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19; misses vb-import-rs-05 (missed by every lane) and vb-eval-r1-pr2-help-exit-code (the model reports the same defect at excerpt line 160 while the comparator line is 149 — an 11-line drift from the fix commit, reproduced on three single-entry runs). Target was to keep 57/58; the shortfall is the one Go drift miss and is recorded here as open.

2026-12-12 14:06 WIB — [veriforge] [replay] — re-measure after the temp-shard cleanup: the four shards were rebuilt from the pristine source dataset at /var/lib/veriforge/eval-dataset (58 confirmed entries), the binary rebuilt from the integration worktree, and the AI service on 127.0.0.1:8111 unchanged — 56/58 caught (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19; misses are vb-import-rs-05 (as in every lane) and vb-eval-r1-pr2-help-exit-code — the model reports the real fs.Parse help path at excerpt line 160 while the stored comparator line is 149 (it points at the "Anomalies:" print), an 11-line gap outside the 5-line replay window; the dataset is out of scope, so the window was not widened and the 57/58 target stays open at 56/58.
