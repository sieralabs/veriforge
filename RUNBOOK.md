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
