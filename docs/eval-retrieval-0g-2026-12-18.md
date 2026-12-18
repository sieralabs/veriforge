# Veriforge Retrieval Upgrade — 4-Config Held-Out Evaluation (18 Dec 2026)

## Objective

Measure three flag-gated retrieval layers incrementally on the **same held-out benchmark** with **identical reviewer prompts** (`muse-ember-1.1`, temperature `0`, deterministic citation verification) and enable in production **only** the layers that beat the previous configuration:

- **Config A (Baseline):** Local 384-dim hashed n-gram embedder (`source=local`)
- **Config B (`+ 0G Embedding`):** 0G router `qwen3-embedding-8b` (4096-dim, 32K ctx, `$0.01/1M` LIST)
- **Config C (`+ Local Reranker`):** Local `Qwen3-Reranker-0.6B` (Apache-2.0, Q8_0 GGUF, CPU top-50 → top-5)
- **Config D (`+ 0GM-2.0 Memory`):** 0GM-2.0 cross-session pattern memory over Config B (strict zero-customer-code allowlisted concept-tag queries, `$2/1M` input / `$12/1M` output / `$3/1M` memory write & renewal LIST)

## Strict Isolation & Privacy Guarantees

1. **Zero held-out leakage:** All held-out measurement entries are rejected by `IsMeasurementOrHeldOut()` before index build, 0GM archival, or runtime injection. Held-out entry contents and identifiers are never published.
2. **Deterministic citation gate:** Every finding emitted under any retrieval config must pass deterministic diff citation verification; a Bug Bank hint alone never creates a finding.
3. **Zero customer code into 0GM-2.0:** `sync-0gm-memory` archives only adjudicated production Bug Bank patterns (~78 tokens each). Runtime 0GM recall sends only language names, fixed allowlisted structural concept tags, and bank class names.
4. **Minimized query privacy for 0G embeddings:** Only changed hunks and enclosing signatures (secret-redacted before dispatch) are embedded.

## Benchmark Summary (12 Held-Out Bugs + 4 Clean Traps)

Measured on **18 Dec 2026 (UTC)** against the 4,109-pattern production index (prior to wave-16/17 seed promotions; all four configs evaluated against the same index and identical 12 stratified held-out bugs across Go, Python, Rust, TypeScript plus 4 clean traps):

| Config | Layer Stack | Recall@5 | Hint Hit Rate | Avg Top Sim | Held-Out Caught | Precision / Clean Traps | Retrieval p50 / p95 | List Cost / Review | Production Flag |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| **A** | Local 384-dim baseline | 3/12 (25.0%) | 11/12 (91.7%) | 0.290 | 6/12 (50.0%) | 100% (4/4 traps, 0 FP) | 2ms / 4ms | `$0.000000` | Always-on fail-open fallback |
| **B** | `+ 0G qwen3-embedding-8b` | **7/12 (58.3%)** | **12/12 (100%)** | **0.577** | **8/12 (66.7%)** | **100% (4/4 traps, 0 FP)** | **3.0s / 5.4s** | **`$0.000005`** | **ON** (`VERIFORGE_BUGBANK_0G_EMBED_ENABLED=true`) |
| **C** | `+ Local Qwen3-Reranker-0.6B` (CPU) | 6/12 (50.0%) | 12/12 (100%) | 0.562 | 6/12 (50.0%) | 100% (4/4 traps, 0 FP) | 71.5s / 94.1s | `$0.000005` | **OFF** (`VERIFORGE_BUGBANK_RERANK_ENABLED=false`) |
| **D** | `+ 0GM-2.0 memory` (over Config B) | 7/12 (58.3%) | 12/12 (100%) | 0.577 | 7/12 (58.3%)* | 100% (4/4 traps, 0 FP) | 9.8s / 14.5s | `$0.145519` | **OFF** (`VERIFORGE_BUGBANK_0GM_ENABLED=false`) |

*\*Config D had 1 AI analyze client timeout (193.7s) on a held-out entry; all 16/16 retrieval queries completed within the 30s timeout and failed open cleanly where 0GM returned no matching archived ID.*

## Layer-by-Layer Analysis & Flag Decisions

### 1. Config B (`VERIFORGE_BUGBANK_0G_EMBED_ENABLED=true`) — ENABLED
- **Delta vs Config A:** `+33.3 pts` Recall@5 (`3/12 → 7/12`, **2.33×**), `+8.3 pts` Hint Hit Rate (`91.7% → 100%`), **2.0×** stronger top semantic similarity (`0.290 → 0.577`), `+16.7 pts` end-to-end held-out catch rate (`6/12 → 8/12`), **0 false positives** across all 4 clean traps.
- **Latency & Cost:** `3.0s` p50 / `5.4s` p95 retrieval latency; `$0.000005`/review at `$0.01/1M` LIST price (~200,000 reviews per `$1.00`). Whole-bank indexing (`4,109` patterns) cost `$0.003990` once; incremental wave updates reuse unchanged vectors in `<1s` and embed only new patterns (`+263` wave-16 patterns = `$0.000251`).

### 2. Config C (`VERIFORGE_BUGBANK_RERANK_ENABLED=false`) — DELIBERATELY LEFT OFF
- **Delta vs Config B:** `-8.3 pts` Recall@5 (`7/12 → 6/12`), `-16.7 pts` held-out catch rate (`8/12 → 6/12`), and `+68.5s` p50 latency (`3.0s → 71.5s`, p95 `94.1s`) scoring 50 candidates on 6 CPU cores. Two queries fell back cleanly when cross-encoder scores fell below `min_score=0.05` and one timed out at 90s and failed open cleanly to `0g-embed`.
- **Architecture note:** The pluggable `bugbank.Reranker` interface and Compose `--profile reranker` remain ready to re-benchmark and enable if a low-latency GPU or hosted 0G reranker endpoint becomes available.

### 3. Config D (`VERIFORGE_BUGBANK_0GM_ENABLED=false`) — DELIBERATELY LEFT OFF
- **Delta vs Config B:** `+0.0 pts` Recall@5 (`7/12 → 7/12`), `+6.8s` p50 retrieval latency (`3.0s → 9.8s`, p95 `14.5s`), and **`$0.1455/review`** at LIST prices (~29,000× more expensive than Config B) because memory-backed recall consumes `~47K` prompt tokens + memory renewal tokens per query.
- **Root cause:** Archival compaction succeeded (`4,109/4,109` patterns compacted in 4/4 batches, 86 archived messages), and disabling thinking mode (`chat_template_kwargs: {"enable_thinking": false}`) cut recall latency to ~6–10s. However, under our non-negotiable privacy rule (zero customer code sent to 0GM — only allowlisted structural concept tags), 0GM-2.0 cannot reliably pinpoint novel archived `pb-*` IDs beyond what 4096-dim `qwen3-embedding-8b` already recalls at 29,000× lower cost.

## Reproducing the Benchmark

```bash
veriforge-platform benchmark-retrieval \
  --configs A,B,C,D \
  --dataset /path/to/heldout-dataset \
  --index /var/lib/veriforge/eval-dataset/bugbank-index/qwen3-embedding-8b.vfidx \
  --api-key-file /root/.config/0g-router/api-key \
  --analyze-url http://127.0.0.1:8090/v1/analyze \
  --out retrieval-4config-report.json
```
