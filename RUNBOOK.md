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

2026-12-12 14:46 WIB — [veriforge] [fix] — PR #50 review round: two Devin findings and seven CodeRabbit findings on the matcher — fixed with regression tests that fail on 8873ef6 and pass on the fix: longest unique run in the seed line map, file-identity gate for multi-file diffs, leading blank lines in the placement check, stored start_line precedence, info findings excluded from replay coverage, complete placement suppressing the prefix map, past-excerpt findings rejected once offset, overflow-safe slice bound; gofmt/vet/go test pass, 56/58 replay on the final tree, staged for host commit (signing blocked in sandbox).

2026-12-12 15:26 WIB — [veriforge] [fix] — PR #50 review round on top of 8873ef6: two Devin findings and five CodeRabbit findings applied with regression tests that fail on 8873ef6 and pass on the fix (longest unique run in the seed line map, file-identity gate for multi-file diffs, leading blank lines in the placement check, stored start_line precedence, past-excerpt findings rejected once offset, overflow-safe slice bound); two CodeRabbit findings left open with reasons — excluding low/info findings from replay credit would un-credit 19 of the 56 caught entries, and suppressing the prefix hunk map on a unique complete placement changes which placement wins, so both need a product decision rather than a review fix.

2026-12-12 15:26 WIB — [veriforge] [check] — PR #50 fix tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... all three packages ok, ai-python 146 passed, security-rust 87 passed; combined replay of the 58 confirmed entries in four shards against the integration AI service on 127.0.0.1:8111 — 56/58 caught (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors; misses vb-import-rs-05 (as in every lane) and vb-eval-r1-pr2-help-exit-code (comparator line 149 vs the model's line 160, 11-line drift outside the 5-line window); the 57/58 target stays open by one and the dataset was not touched.

2026-12-12 16:07 WIB — [veriforge] [ship] — host committed the staged review-round fix as a5d5c25 (author 0xcuy, commit tree identical to the staged index: 5 files, +167/−20) and pushed it to integrate/combined-catch-rate; PR #50 head a5d5c25 — CI workflow 6/6 jobs success (Shared contracts, Python AI service, TypeScript dashboard, Go platform, Rust security gateway, Integration and QA) and the CodeRabbit review started.

2026-12-12 16:20 WIB — [veriforge] [fix] — PR #50 review round 3 on a5d5c25: two minor CodeRabbit findings outside the round-2 diff fixed with regression tests — an excerpt stored with CRLF endings now aligns with a diff's LF lines in a multi-file diff, and an excerpt ending with a newline drops only the synthetic empty element instead of tripping the line-count check; both tests fail on a5d5c25 and pass on the fix, staged for host commit.

2026-12-12 16:39 WIB — [veriforge] [check] — round-3 fix tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... all three packages ok, ai-python 146 passed, security-rust 87 passed; combined replay of the 58 confirmed entries in four shards against the integration service on 127.0.0.1:8111 — 56/58 caught (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors, the same two misses (vb-import-rs-05, vb-eval-r1-pr2-help-exit-code); the CRLF and terminal-newline fix did not move the score.

2026-12-12 17:50 WIB — [veriforge] [fix] — PR #50 review round 4 on 1b9c766: `singleFileDiff` counted the "diff --git " text anywhere in the patch, so a single-file diff whose context, added or removed line carried that literal was classified multi-file and lost the placement offset its findings need. It now counts only lines that open with the header prefix, tolerating a trailing carriage return. `TestSingleFileDiffIgnoresMarkerInPatchText` fails on 1b9c766 and passes on the fix; no dataset entry carries the literal in a non-header line and none has more than one header, so the replay cannot move. The retry-contract and whole-excerpt-alignment architecture rows from the same review are recorded as deferred with reasons in PR_BODY.md.

2026-12-12 18:05 WIB — [veriforge] [check] — PR #50 round-4 fix tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... all three packages ok, ai-python 146 passed, security-rust 87 passed (23 + 87 test results); 58-entry replay of the fixed binary in four shards against the integration AI service on 127.0.0.1:8111 — 56/58 (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors, and every entry's verdict identical to the round-3 run; the same two misses remain (vb-eval-r1-pr2-help-exit-code, vb-import-rs-05) and the dataset was not touched.

2026-12-12 19:00 WIB — [veriforge] [fix] — PR #50 review round 5 on 0b2aa49: a seed fixture whose diff spans several files, with no stored start line, still compared the finding's raw excerpt line with the comparator's file line, so a finding labelled with the recorded path could be credited on a coincidence. `matchFinding` now skips that comparison for those entries; a finding that names no line still covers the file and a stored start line still offsets the excerpt. `TestMatchFindingRejectsRawLineForUnplacedMultiFileSeed` fails on 0b2aa49 and passes on the fix. None of the 58 dataset entries has a multi-file diff, so the replay cannot move.

2026-12-12 19:00 WIB — [veriforge] [check] — PR #50 round-5 fix tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... all three packages ok, ai-python 146 tests OK; 58-entry replay in four parallel shards against the integration AI service on 127.0.0.1:8111 — 56/58 (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors, and every entry's verdict identical to the round-4 run; the same two misses remain (vb-eval-r1-pr2-help-exit-code, vb-import-rs-05) and the dataset was not touched. The two Major threads (informational coverage rule, prefix map after a complete placement) stay open as user decisions with their measured reasons.

2026-12-12 20:00 WIB — [veriforge] [fix] — PR #50 review round 6 on a4b4a31: the CodeRabbit review found the replay report kept only caught/missed/error, so an entry whose model review never ran (the AI service answers the deterministic fallback with model_status=failed) read exactly like a measured miss. `EntryVerdict` now records the model_status the worker already decodes; verdicts and the catch rate are unchanged. `TestReplayRecordsModelStatusForUnperformedReview` covers it and does not compile on a4b4a31 (no such field).

2026-12-12 20:00 WIB — [veriforge] [check] — PR #50 round-6 tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... all three packages ok, ai-python 146 tests OK; 58-entry replay in four parallel shards against the integration AI service on 127.0.0.1:8111 — 56/58 (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors, all 58 entries model_status=reviewed and every verdict identical to the round-5 run; dataset untouched.

2026-12-12 20:00 WIB — [veriforge] [review] — PR #50 round-6 review on a4b4a31: CI six jobs success plus the CodeRabbit check; one Major (worker timeout and retry contract) left open as a product decision — Python's duplicate suppression returning the deterministic fallback as completed with model_status=failed is deliberate and pinned by tests/test_review_pipeline.py, the 690s worker deadline matches main, and a distinct in-flight status would have to be agreed across the Python service, the Go worker and contracts/review-result.schema.json; one minor (replay report drops the model status) fixed with a regression test. The two round-2 Majors (informational coverage rule, prefix map after a complete placement) stay open as user decisions.

2026-12-12 20:35 WIB — [veriforge] [review] — PR #50 round-7 review on 84f48f4: CI six jobs success plus the CodeRabbit check; one inline minor (a zero-line comparator lost its file-only coverage once a CRLF excerpt normalized against an LF diff completed the strict walk) and one architecture minor (a finite model timeout above the provider cap was replaced with the 300s default instead of being clamped), both fixed with regression tests; the retry-contract Major and the two round-2 Majors stay open as user decisions.

2026-12-12 20:35 WIB — [veriforge] [fix] — PR #50 round-7 fixes on 84f48f4: matchFinding settles a zero-line comparator before any seed alignment runs (services/platform-go/eval_cli.go), so file-level coverage survives a completed strict walk, pinned by TestMatchFindingKeepsFileOnlyCoverageWhenStrictWalkCompletes; ModelConfig.from_env clamps an oversized VERIFORGE_AI_MODEL_TIMEOUT_SECONDS to the 3570s provider cap with a warning instead of falling back to 300s, pinned by ModelTimeoutConfigTests — both tests fail on 84f48f4 and pass on the fix.

2026-12-12 20:45 WIB — [veriforge] [check] — PR #50 round-7 tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... ok for all three packages, ai-python 149 tests OK; 58-entry replay of the round-7 binary in four shards against the integration AI service on 127.0.0.1:8111 — 56/58 (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors, all 58 entries model_status=reviewed and every verdict identical to round 6; misses unchanged (vb-eval-r1-pr2-help-exit-code, vb-import-rs-05).

2026-12-12 21:10 WIB — [veriforge] [review] — PR #50 round-8 review on 3b9048c: CI six jobs success plus the CodeRabbit check; one inline minor (the Go worker still discarded a finite model timeout above the 3570s provider cap and derived its deadline from the 300s default while the Python adapter clamped to the cap, so a slow review could be recorded as a failed attempt under a live provider call) fixed with a regression test; one trivial architecture row (prefix-map credit after a unique complete placement) deferred as the placement rule reserved for the user.

2026-12-12 21:10 WIB — [veriforge] [fix] — PR #50 round-8 fix on 3b9048c: derivedWorkerHTTPTimeout clamps a finite VERIFORGE_AI_MODEL_TIMEOUT_SECONDS to aiMaxProviderSeconds, so 3580s yields a 3570s provider budget and a 7230s deadline on both sides; inf, -inf, nan, -1, 0 and hexadecimal values still fall back to the default — pinned by TestWorkerTimeoutClampsOversizedProviderBudget, red on 3b9048c.

2026-12-12 21:30 WIB — [veriforge] [check] — PR #50 round-8 tree: gofmt -l clean, go vet ./... exit 0, go test -count=1 ./... ok for all three packages, ai-python 149 tests OK; 58-entry replay of the round-8 binary in four shards against the integration AI service on 127.0.0.1:8111 — 56/58 (96.6%), Go 20/21, Python 8/8, Rust 9/10, TypeScript 19/19, 0 errors, all 58 entries model_status=reviewed and every verdict identical to round 7; misses unchanged (vb-eval-r1-pr2-help-exit-code, vb-import-rs-05).
2026-12-13 20:53 WIB — [veriforge] [train] — Round 4 TS lane: 8 new planted bugs in classes not used in rounds 1-3 (truncated HMAC prefix, sibling-prefix traversal, 2^53 precision collision, prototype-chain grant bypass, swallowed-error cursor advance, uncancelled reader on truncation, lost update, lookalike-host SSRF) plus 6 traps that look buggy but are correct. Before: 8/8 bugs caught, 0/6 traps strictly clean (10 low advisories, 33 findings); after the prompt's proven-failure-path rule replaced the suspicion rule: 8/8 caught, 6/6 traps with zero findings, 11 findings, mean latency 27.0→18.4 s. Round-3 re-run: 8/8 caught, both traps zero findings. ai-python 149 OK; tsc strict on samples and fixed copies, buggy harness 8 failures, fixed 14/14. RESULT-round4.md. — staged.

## 2026-12-13 — Round 4: prompt precision gate (falsify before report)

Measurement round (local `.h2h-go/round4/`, not part of the PR diff): 8 new
planted Go bugs and 6 correct traps. The old prompt's causal recall rule
("any logic fragment must return a finding") flagged all 6 traps — 8 false
positive findings — while still catching 8/8 bugs.

Prompt change in `services/ai-python/model_adapter.py`, general by category:

- Before reporting, try to falsify the candidate against the shown code
  (guard, documented contract, standard-library guarantee).
- The mandatory finding now applies only when the excerpt shows a checklist
  violation, not to every logic fragment.
- An empty findings list is correct when the shown lines settle the
  suspicious construct as correct.
- Named non-defect categories: performance-only lock choices, documented
  best-effort drops, bounded defers in constant loops, shell-free exec with
  an option terminator, path containment checks, scheduling-only randomness,
  idempotent Close.

Result: bugs 8/8 and traps 6/6 clean on round 4; round-3 regression 8/8 bugs
and 2/2 traps clean (previously both traps were flagged). Recall is
unchanged on both sets; CSV-injection and seeded-RNG security cases were
still caught.

- Tests: `test_prompt_requires_a_finding_for_logic_fragments` updated for the
  qualified clause; Python suite 142 OK; platform `go test ./...` ok; all 14
  sample modules build, vet and gofmt clean.
- Rollback: revert the prompt hunks; the gate is self-contained in
  `_SYSTEM_PROMPT`.

2026-12-14 02:20 WIB — [implementation] — open public review API accepts a GitHub pull request URL or unified diff without credentials, with per-IP sliding-window admission and fixed-host GitHub retrieval — implemented with focused Go and contract coverage.
2026-12-14 02:40 WIB — [implementation] — one-link public review page accepts a GitHub pull request URL at /review without credentials and polls the open review API — implemented with dashboard unit coverage.
2026-12-14 02:50 WIB — [review-fix] — open review API and public page findings addressed, including redirect bounds, proxy-aware rate identity, deterministic replay, patch parsing, development proxying, and model-status display — validated locally.

2026-12-14 03:18 WIB — [fix] — open review API added owner IP/CIDR allowlist, durable admitted-input metadata, stable-head pull preparation, character-safe truncation, multi-file diff parsing, and runtime nginx upstream resolution — local Go, race, Python contract, and nginx replacement validation passed.
2026-12-14 03:20 WIB — [stack] — public review page PR absorbed the hardened open API base and retained the owner rate-limit allowlist documentation — Go, Python contract/integration, dashboard unit, typecheck, and build validation passed.
2026-12-14 03:23 WIB — [review-fix] — open review API sparse-diff reconstruction is memory-bounded and durable warning validation now accepts every admissible fallback warning — Go, race, and Python validation passed.
2026-12-14 03:24 WIB — [stack] — public review page PR absorbed the memory-bound sparse-diff and durable-warning fixes — Go, dashboard unit, typecheck, and build validation passed.
2026-12-14 03:32 WIB — [implementation] — open review recording now persists terminal outcomes, model provenance, truncation metadata, and public CodeRabbit comparator comments with one bounded retry and schema validation — local Go, race, Python, and real-PR E2E validation passed.
2026-12-14 03:42 WIB — [review-fix] — open review rate limiting now normalizes IPv4-mapped allowlist CIDRs, isolates tests from operator env, and documents exact trusted-proxy counting for public staging ingress — Go tests and vet passed.
2026-12-14 03:51 WIB — [implementation] — Veriforge SDK and stdio MCP package now expose open PR/diff review and polling tools without credentials — npm build, eight SDK tests, and a real public-PR MCP E2E passed.
2026-12-14 03:57 WIB — [review-fix] — SDK and MCP review fixes now require HTTPS for remote endpoints, package the stdio launcher, and extend submission timeouts so queued reviews retain their job IDs — npm tests, packaging check, and launcher MCP E2E passed.
2026-12-14 04:06 WIB — [review-fix] — open review lifecycle now versions open-input persistence separately and atomically pins waited admissions against terminal-result eviction — Go, vet, and race validation passed.
2026-12-14 04:24 WIB — [review-fix] — open review recording now preserves admitted replay snapshots and terminal timestamps, recovers partial terminal recordings without resurrecting quota evictions, deduplicates comparator collection per job, bounds comparator promotion to reviewed lines, and counts model-name limits in runes — Go, vet, and race validation passed.
2026-12-14 04:29 WIB — [stack] — SDK and MCP PR absorbed the hardened open review recording base — Go, vet, TypeScript build, and SDK tests passed.
2026-12-14 04:32 WIB — [review-fix] — open review recording recovery now skips absent recordings, terminal write retries are bounded, failed comparator collection can retry on replay, and recordings are isolated by admission run — Go, vet, race, and Python contract validation passed.
2026-12-14 04:36 WIB — [review-fix] — open review waiter pins are now released only by requests whose pinned submission succeeded — Go, vet, and race validation passed.
2026-12-14 04:38 WIB — [stack] — public review page PR absorbed the waiter-pin admission fix — Go, dashboard unit, and typecheck validation passed.
2026-12-14 04:40 WIB — [stack] — open review recording PR absorbed the waiter-pin admission fix — merge validation passed.
2026-12-14 04:34 WIB — [stack] — SDK and MCP PR absorbed recording recovery and waiter-pin fixes — merge validation passed.
2026-12-14 04:33 WIB — [review-fix] — SDK and MCP submissions now use polling-safe MCP defaults, cover the maximum server wait in SDK timeouts, and refuse unvalidated redirects — TypeScript build and nine SDK tests passed.
2026-12-14 04:32 WIB — [review-fix] — open review recording recovery now skips absent recordings, terminal write retries are bounded, failed comparator collection can retry on replay, and recordings are isolated by admission run — Go, vet, race, and Python contract validation passed.
2026-12-14 04:37 WIB — [review-fix] — open review recording recovery now distinguishes never-written recordings from quota evictions with a lifecycle-pruned eviction index and non-recreating partial replay — Go, vet, and race validation passed.
2026-12-14 04:45 WIB — [review-fix] — open review recording eviction markers are lifecycle-bounded per-job files, and recovered missing recordings retain persisted submission and completion timestamps — Go, vet, race, and Python contract validation passed.
2026-12-14 04:47 WIB — [review-fix] — SDK clients now honor VERIFORGE_BASE_URL when no explicit base URL is passed — TypeScript build and ten SDK tests passed.
2026-12-14 04:47 WIB — [e2e] — SDK and MCP PR absorbed lifecycle-bounded recording recovery fixes, and launcher-level MCP polling completed real public PR 58 with schema-valid recording and 29 comparator comments — local E2E passed.
2026-12-14 04:50 WIB — [review-fix] — open review recording now survives owned cancellations and restarts during delayed empty-comparator retries without recreating evicted records — Go, vet, race, and Python contract validation passed.
2026-12-14 04:50 WIB — [stack] — SDK and MCP PR absorbed cancellation and interrupted-comparator recording recovery fixes — Go, vet, TypeScript build, and ten SDK tests passed.
2026-12-14 04:57 WIB — [review-fix] — open review comparator retries now preserve their original deadline across restart or resubmission instead of fetching early — Go, vet, race, and Python contract validation passed.
2026-12-14 05:00 WIB — [review-fix] — open review comparator retry slots are scoped by admission so replacement reviews cannot be blocked by stale timers — Go, vet, and race validation passed.
2026-12-14 05:00 WIB — [review-fix] — SDK clients with an explicit base URL now construct in runtimes without Node process globals — TypeScript build and eleven SDK tests passed.
2026-12-14 05:00 WIB — [stack] — SDK and MCP PR absorbed admission-scoped comparator retry fixes — Go, vet, TypeScript build, and eleven SDK tests passed.
2026-12-14 05:00 WIB — [e2e] — launcher-level MCP polling completed real public PR 58 against the current stack with schema-valid recording — local E2E passed.
2026-12-14 05:02 WIB — [review-fix] — persistence documentation now accurately accepts schema versions one through four and requires backup-pair rollback with externally reconciled post-checkpoint work — documentation validation passed.
2026-12-14 05:04 WIB — [review-fix] — open review input preparation is bounded by a configurable worker pool so concurrent public GitHub downloads cannot exhaust memory — Go, vet, race, and documentation validation passed.
2026-12-14 05:06 WIB — [review-fix] — staging Compose now passes VERIFORGE_OPEN_PREPARATION_CONCURRENCY into the platform container — configuration validation passed.
2026-12-14 05:13 WIB — [review-fix] — open review recovery now replaces complete recordings whose admission identity belongs to an expired reused job — Go, vet, and race validation passed.
2026-12-14 05:14 WIB — [ci-fix] — reused-admission recovery regression coverage now waits for comparator completion before cleanup — repeated Go regression validation passed.
2026-12-14 05:26 WIB — [review-fix] — open review busy rejections no longer consume per-IP budget, and preparation concurrency fallback semantics are documented — Go, vet, race, and documentation validation passed.
2026-12-14 05:29 WIB — [review-fix] — open review rate admission again gates decoding while preparation-busy rejections refund exact sequenced charges — Go, vet, and race validation passed.
2026-12-14 05:33 WIB — [review-fix] — open review recording now uses atomic admitted-run snapshots, admission-scoped terminal retry keys, eviction-respecting terminal writes, lifecycle-preserving retry timing, byte-bounded comparator text, and lifecycle-independent pending comparator recovery — Go, vet, and race validation passed.
2026-12-14 05:37 WIB — [review-fix] — open review pending-comparator disk recovery now yields to lifecycle-backed recovery so reviewed excerpts remain available for eval promotion — Go, vet, and race validation passed.
2026-12-14 05:41 WIB — [review-fix] — open review loopback allowlist exemption no longer applies to requests carrying untrusted forwarded headers, while direct owner localhost access remains unlimited — Go, vet, race, and documentation validation passed.
2026-12-14 05:42 WIB — [review-fix] — the public review page now mounts without constructing operator adapter configuration, and the page branch absorbed the untrusted-proxy rate-limit fix — dashboard typecheck, tests, and build passed.
2026-12-14 05:44 WIB — [review-fix] — open review status now falls back to durable recordings after lifecycle eviction while preserving recorded metadata and findings — Go validation passed after the lower-stack cascade.
2026-12-14 05:47 WIB — [review-fix] — SDK and MCP documentation now define durable polling after lifecycle eviction, exact wait override semantics, and the shared-MCP rate-identity deployment hazard — SDK, MCP, and Go validation passed.
2026-12-14 05:49 WIB — [review-fix] — unfinished recorded open reviews no longer resurrect as perpetual queued work after lifecycle loss, so polling clients terminate instead of waiting forever — Go, vet, and race validation passed.
2026-12-14 05:49 WIB — [review-fix] — comparator promotion now requires a reviewer-visible nonblank line and retries eval write failures without refetching comments — Go, vet, race, and regression validation passed.
2026-12-14 05:53 WIB — [review-fix] — open review admission identity now resumes above persisted recording identifiers after process-local lifecycle loss — Go, vet, race, and schema migration validation passed.
2026-12-14 05:53 WIB — [review-fix] — eval candidate retry budgets now discard exhausted keys while preserving bounded no-refetch retries — Go regression validation passed.
2026-12-14 05:56 WIB — [review-fix] — open review capacity now reserves authenticated lifecycle slots, refunded preparation admissions report corrected rate headers, and wait_seconds follows validated smaller-of semantics — Go vet and race validation passed.
2026-12-14 05:58 WIB — [stack] — public review page PR absorbed authenticated-capacity, refunded-rate-header, and validated-wait fixes while removing stale runbook conflict markers — merge conflict resolution validated.
2026-12-14 06:00 WIB — [stack] — open review recording PR absorbed authenticated-capacity, refunded-rate-header, and validated-wait fixes — merge conflict resolution validated.
2026-12-14 06:02 WIB — [stack] — SDK and MCP PR absorbed the recording and open API review fixes — merge conflict resolution validated.
2026-12-14 06:03 WIB — [review-fix] — SDK and MCP documentation now matches the smaller-of open review wait semantics — documentation validation passed.
2026-12-14 06:06 WIB — [review-fix] — durable capacity admission no longer evicts persisted reviews, invalid wait values are rejected before queueing, and public capacity reservation cannot capture same-named authenticated tenants — focused Go regression validation passed.
2026-12-14 06:08 WIB — [stack] — public review page PR absorbed durable-capacity, pre-queue wait validation, and authenticated-tenant capacity fixes — merge conflict resolution validated.
2026-12-14 06:10 WIB — [stack] — open review recording PR absorbed durable-capacity, pre-queue wait validation, and authenticated-tenant capacity fixes — merge conflict resolution validated.
2026-12-14 06:12 WIB — [stack] — SDK and MCP PR absorbed durable-capacity, pre-queue wait validation, authenticated-tenant capacity, and recording fixes — merge conflict resolution validated.
2026-12-14 06:36 WIB — [review-fix] — open review admission now preserves authenticated results during eviction, fairly alternates worker access, requires public provenance for polling, validates explicit zero waits before queueing, refunds capacity-only rejections, preserves literal b directories, and documents trusted proxy header handling — Go vet, race, and contract validation passed.
2026-12-14 06:38 WIB — [stack] — public review page PR absorbed open capacity, provenance, scheduler, wait validation, and proxy documentation fixes — merge conflict resolution validated.
2026-12-14 06:41 WIB — [stack] — open review recording PR absorbed open capacity, provenance, scheduler, wait validation, and proxy documentation fixes — merge conflict resolution validated.
2026-12-14 06:43 WIB — [stack] — SDK and MCP PR absorbed open capacity, provenance, scheduler, wait validation, recording, and proxy documentation fixes — merge conflict resolution validated.
2026-12-14 06:47 WIB — [review-fix] — open review capacity is now accounted by public-admission count, memory pressure is preflighted before expensive input preparation, and only pre-preparation capacity rejections are refunded — Go vet and race validation passed.
2026-12-14 06:49 WIB — [stack] — public review page PR absorbed public-capacity accounting and preparation preflight fixes — merge conflict resolution validated.
2026-12-14 06:51 WIB — [stack] — open review recording PR absorbed public-capacity accounting and preparation preflight fixes — merge conflict resolution validated.
2026-12-14 06:53 WIB — [stack] — SDK and MCP PR absorbed public-capacity accounting, preparation preflight, and recording fixes — merge conflict resolution validated.
2026-12-14 06:57 WIB — [review-fix] — capacity rejection no longer blocks deterministic replay because expensive preparation is attempted within the per-IP budget and capacity races remain metered — replay and race validation passed.
2026-12-14 06:59 WIB — [stack] — public review page PR absorbed capacity replay preservation and metered preparation accounting — merge conflict resolution validated.
2026-12-14 07:01 WIB — [stack] — open review recording PR absorbed capacity replay preservation and metered preparation accounting — merge conflict resolution validated.
2026-12-14 07:03 WIB — [stack] — SDK and MCP PR absorbed capacity replay preservation, metered preparation accounting, and recording fixes — merge conflict resolution validated.
2026-12-14 07:08 WIB — [e2e] — final stacked head was built and exercised locally against real public PR 58 through the unauthenticated endpoint; the review completed with four files, model provenance, and a recording, while comparator refresh was rate-limited by GitHub public API — result: passed with comparator limitation documented in the recording PR.
2026-12-14 06:46 WIB — [review-fix] — SDK long waits now cap server-side waiting below native fetch header limits and continue by job polling, while MCP deployment docs clarify shared per-IP rate identity — SDK tests and workspace build passed.
2026-12-14 06:50 WIB — [review-fix] — SDK wait deadlines now start before the initial submission so requested short waits are not doubled by polling — targeted regression and all SDK tests passed.
2026-12-14 07:02 WIB — [review-fix] — open review recording now scopes eviction markers and exact eval reports by admission, retries captured eval writes after lifecycle eviction, retains unconfirmed terminal notifications, documents status fallback, and isolates handler test recordings — Go vet and race validation passed.
2026-12-14 07:04 WIB — [stack] — SDK and MCP PR absorbed admission-scoped recording recovery and terminal-notification retention fixes — merge conflict resolution validated.
2026-12-14 07:05 WIB — [review-fix] — stale open review admissions can no longer recreate or clear newer replacement eviction markers — focused regression and Go race validation passed.
2026-12-14 07:06 WIB — [stack] — SDK and MCP PR absorbed stale-admission recording eviction protection — merge conflict resolution validated.
2026-12-14 07:08 WIB — [review-fix] — admission recovery now reserves identifiers recorded in eviction markers so fresh post-restart reviews are not blocked by stale markers — focused regression and Go race validation passed.
2026-12-14 07:13 WIB — [review-fix] — open admission now confirms uncertain cancellations before replay, bounds aggregate retained review bytes, and caps synchronous waiters per job — Go vet, race, and focused regression validation passed.
2026-12-14 07:15 WIB — [stack] — public review page PR absorbed cancellation-durability, retained-content, and waiter-cap fixes — merge conflict resolution validated.
2026-12-14 07:17 WIB — [stack] — open review recording PR absorbed cancellation-durability, retained-content, waiter-cap, and admission-marker fixes — merge conflict resolution validated.
2026-12-14 07:18 WIB — [stack] — SDK and MCP PR absorbed cancellation-durability, retained-content, waiter-cap, and recording admission fixes — merge conflict resolution validated.
2026-12-14 07:24 WIB — [review-fix] — public retained-content pressure now prefers public eviction, reserves authenticated byte headroom, and cloned diff paths no longer retain whole input diffs — Go vet and race validation passed.
2026-12-14 07:19 WIB — [fix] — Hardened open review input contracts, diff parsing, preparation cancellation, and omission reporting for PR #59 — go race tests and contract tests passed.
2026-12-14 07:26 WIB — [stack] — public review page PR absorbed authenticated byte-headroom, public-eviction, and diff-backing fixes — merge conflict resolution validated.
2026-12-14 07:28 WIB — [stack] — open review recording PR absorbed authenticated byte-headroom, public-eviction, and diff-backing fixes — merge conflict resolution validated.
2026-12-14 07:29 WIB — [stack] — SDK and MCP PR absorbed authenticated byte-headroom, public-eviction, diff-backing, and recording admission fixes — merge conflict resolution validated.
2026-12-14 07:32 WIB — [review-fix] — dashboard development proxy configuration now honors Vite environment files while preserving process-environment precedence — dashboard tests and build passed.
2026-12-14 07:36 WIB — [stack] — public review page PR absorbed open review preparation and contract hardening — merge conflict resolution validated.
2026-12-14 07:20 WIB — [stack] — open review recording PR absorbed dashboard proxy, preparation, and contract hardening — merge conflict resolution validated.
2026-12-14 07:21 WIB — [stack] — SDK and MCP PR absorbed dashboard proxy, preparation, and contract hardening — merge conflict resolution validated.
2026-12-14 07:22 WIB — [review-fix] — open review metadata warnings are capped within durable snapshot limits — focused regression validation passed.
2026-12-14 07:23 WIB — [review-fix] — unified diff parsing now preserves filenames ending in spaces — parser regression validation passed.
2026-12-14 07:23 WIB — [stack] — public review page PR absorbed warning-cap and space-ending-path fixes — merge conflict resolution validated.
2026-12-14 07:24 WIB — [stack] — open review recording PR absorbed warning-cap and space-ending-path fixes — merge conflict resolution validated.
2026-12-14 07:25 WIB — [stack] — SDK and MCP PR absorbed warning-cap and space-ending-path fixes — merge conflict resolution validated.
2026-12-14 07:33 WIB — [review-fix] — open review recording now bounds encoded content, retries terminal writes deterministically, resumes startup comparator work, preserves admission ordering, and scopes promotion comparisons — Go race and contract validation passed.
2026-12-14 07:33 WIB — [stack] — SDK and MCP PR absorbed open review recording recovery hardening — merge conflict resolution validated.
2026-12-14 07:37 WIB — [review-fix] — open review recordings now retain bounded reviewed excerpts for startup promotion recovery and clips partial trailing lines out of reviewed evidence — Go race and contract validation passed.
2026-12-14 07:40 WIB — [review-fix] — open review recording recovery now preserves completed evidence after lifecycle eviction, bounds comparator write retries, and fits recordings without sacrificing primary evidence — Go race and contract validation passed.
2026-12-14 07:42 WIB — [review-fix] — comparator GitHub fetches now run outside recorder stripes so unrelated terminal writes remain nonblocking — Go race validation passed.
2026-12-14 07:43 WIB — [stack] — SDK and MCP PR absorbed recording evidence, bounded retry, and nonblocking comparator fixes — Go race, contract, SDK, and workspace build validation passed.
2026-12-14 07:47 WIB — [review-fix] — open review excerpts now clip aggregate budgets only at line boundaries, duplicate comparator fetches are coordinated per admission, and eviction markers are fsynced before deletion — Go race and contract validation passed.
2026-12-14 07:48 WIB — [stack] — SDK and MCP PR absorbed comparator coordination, line-boundary clipping, and durable eviction fixes — Go race, contract, SDK, and workspace build validation passed.
2026-12-14 07:50 WIB — [review-fix] — whitespace-only raw files now remain reviewable unless truncation itself removed every source line — Go race and contract validation passed.
2026-12-14 07:54 WIB — [review-fix] — open diff reconstruction now skips out-of-window sparse patches under a bounded work budget and retained-byte accounting includes warning metadata — Go race and contract validation passed.
2026-12-14 07:55 WIB — [stack] — public review page PR absorbed sparse-reconstruction and retained-warning accounting fixes — Go race, contract, and dashboard validation passed.
2026-12-14 07:56 WIB — [review-fix] — mixed sparse hunks now mark excerpts truncated when out-of-window changes are omitted — Go race validation passed.
2026-12-14 07:57 WIB — [stack] — public review page PR absorbed mixed sparse-hunk truncation reporting — Go race, contract, and dashboard validation passed.
2026-12-14 07:58 WIB — [stack] — open review recording PR absorbed sparse-reconstruction, warning-accounting, and mixed-hunk truncation fixes — Go race and contract validation passed.
2026-12-14 07:59 WIB — [stack] — SDK and MCP PR absorbed sparse-reconstruction and recording recovery cascade fixes — Go race, contract, SDK, and workspace build validation passed.
2026-12-14 08:00 WIB — [e2e] — final stacked head was rebuilt and exercised locally against real public PR 58 through the unauthenticated endpoint; HTTP 200 completed with four files, model provenance, four recorded excerpts, and a schema-valid recording, while comparator refresh remained GitHub public-rate-limited — result: passed with comparator limitation documented.
2026-12-14 08:19 WIB — [fix] — added SDK regression coverage for capping the initial open-review server wait inside the native fetch headers window — result: SDK tests pass.
2026-12-14 08:22 WIB — [fix] — made the MCP server constructible in memory for tests, changed the launcher to invoke its exported entrypoint, and added workspace MCP protocol coverage — result: build, SDK tests, MCP tests, and launcher initialize/tools-list validation pass.
2026-12-14 08:24 WIB — [fix] — corrected the MCP source launch documentation to use the package launcher now that the server module exports an explicit entrypoint — result: launcher validation passes.
2026-12-14 08:34 WIB — [fix] — hardened open-review recording against lifecycle eviction, replay timestamp drift, replacement growth after quota failure, duplicate retry owners, deterministic-admission eval collisions, Unicode line-number mismatch, offline test leakage, and newline-boundary clipping — result: Go unit and race tests pass locally.
2026-12-14 08:34 WIB — [stack] — SDK and MCP PR absorbed the open-review recording lifecycle hardening cascade — Go, contract, SDK, MCP, and workspace build validation passed.
2026-12-14 08:42 WIB — [fix] — retained fresh recording eviction markers after lifecycle expiry while bounding marker retention by age and count, preventing delayed same-admission terminal writes from resurrecting evicted recordings — result: Go validation passes locally.
2026-12-14 08:43 WIB — [stack] — SDK and MCP PR absorbed the recording eviction-marker retention cascade — Go, MCP, SDK, and workspace build validation passed.
2026-12-14 09:04 WIB — [fix] — resolved six fresh recording review findings covering exact comparator paths, retry-test synchronization, atomic eviction marker publication, admission timestamps, cross-admission terminal replacement, and CRLF clipping — result: Go unit and race tests pass locally.
2026-12-14 09:05 WIB — [stack] — SDK and MCP PR absorbed recording admission and eviction-handling fixes — Go, MCP, SDK, and workspace build validation passed.
2026-12-14 09:08 WIB — [e2e] — rebuilt latest stacked head and exercised the unauthenticated endpoint against real public PR 58; HTTP 200 completed with four files, admission and lifecycle timestamps, model provenance, four bounded excerpts, and a schema-valid recording, while comparator refresh remained GitHub public-rate-limited — result: passed with comparator limitation documented.
2026-12-14 09:29 WIB — [fix] — resolved three remaining recording review findings by confirming eviction-marker durability, fitting records after final timestamps, and preserving recording-budget truncation across terminal-first/queued-first ordering — result: Go unit and race tests pass locally.
2026-12-14 09:30 WIB — [stack] — SDK and MCP PR absorbed recording truncation-durability fixes and final endpoint validation — Go, MCP, SDK, and workspace build validation passed.
2026-12-14 09:42 WIB — [fix] — accepted the API trailing-slash pull request URL form in the SDK guard shared by the MCP tool — SDK and MCP tests plus workspace build passed.
2026-12-14 09:43 WIB — [fix] — replaced eviction markers inherited from older admissions before deleting a replacement recording — targeted and full Go tests passed.
2026-12-14 09:44 WIB — [stack] — SDK and MCP PR absorbed eviction-marker replacement fixes — Go, 14 SDK, MCP, and workspace build validation passed.
2026-12-14 09:45 WIB — [e2e] — rebuilt final head and exercised the unauthenticated endpoint against real public PR 58; HTTP 200 completed with one smoke finding, four exact-content files, model provenance, admission and lifecycle timestamps, and a schema-valid recording, while comparator refresh remained GitHub public-rate-limited — passed with comparator limitation documented.
2026-12-14 09:55 WIB — [fix] — reduced the initial SDK server wait budget so pull request preparation cannot consume the native fetch headers timeout — 14 SDK tests passed.
2026-12-14 10:04 WIB — [fix] — preserved the accepted open-review job ID when SDK polling cannot continue — 15 SDK tests passed.
2026-12-14 10:19 WIB — [stack] — PR #60 and PR #62 merged on owner order (b356570, 222710a); this SDK/MCP PR retargeted to main at fe2c695 with all CI jobs green — local verification passed.
2026-12-14 10:19 WIB — [e2e] — SDK submit and poll plus MCP launcher tools completed real public PR 58 against the locally built platform at fe2c695 (completed, model reviewed, 4 files) — passed.
2026-12-14 16:08 WIB — [fix] — terminal open-review resubmissions now start a fresh admission that refreshes recordings, and staging Compose prepares recording directory ownership before platform startup — result: Go tests, race tests, Compose render, and repeated real-PR local E2E passed; comparator refresh was GitHub rate-limited locally.
2026-12-14 19:33 WIB — [fix] — recording initialization now recursively assigns pre-existing recording files to the platform UID while preserving the directory mode — result: Compose render passed and the droplet recording file ownership was repaired manually.
2026-12-14 19:53 WIB — [fix] — legacy recordings without admission IDs now reset before adoption by a replacement run while preserving comparator retry backoff — result: unit, race, compose, and repeated local diff E2E passed; the refreshed recording reached admission 2.
2026-12-14 19:58 WIB — [fix] — legacy admission-zero eviction markers no longer block newer replacement recordings while same-admission zero replays remain blocked — result: focused eviction tests passed.
2026-12-14 20:55 WIB — [fix] — legacy lifecycle recovery now preserves comparator backoff and input metadata while derived legacy admissions remain subject to eviction without consuming sequential admission IDs — result: Go tests, vet, race tests, and repeated local diff E2E passed; the refreshed recording reached admission 2.
2026-12-14 23:40 WIB — [fix] — legacy open-review eval entries now dedupe through exact zero and earlier admission IDs without fuzzy content matching — result: unit, vet, and focused race validation passed.
2026-12-14 23:58 WIB — [fix] — derived legacy admissions no longer trigger sequential legacy ID scans, and live intentional eviction now acknowledges terminal archive skips — result: unit, vet, and focused race validation passed.
2026-12-15 00:23 WIB — [fix] — recorder comparator-concurrency regression test now uses a scheduling-tolerant deadline — result: repeated focused test and vet passed.
2026-12-15 00:32 WIB — [fix] — archive acknowledgements are monotonic so delayed callbacks or startup recovery cannot overwrite a newer admission acknowledgement — result: unit, vet, and focused race validation passed.
2026-12-15 00:43 WIB — [e2e] — repeated local diff-input open-review E2E on the latest head completed twice with one deterministic recording refreshed to admission 2 — result: passed.
