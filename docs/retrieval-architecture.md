# Veriforge Retrieval Upgrade Architecture

## Source of Truth & Precision Gate

The deterministic curated Bug Bank remains the sole source of truth for pattern definitions. Optional neural recall, local reranking, and memory layers only choose and remember candidate patterns from the production bank:

1. **Deterministic precision gate:** Every finding produced during a review still passes deterministic citation verification against the submitted diff/source. A retrieved hint alone never creates a finding.
2. **Held-out isolation:** Measurement and held-out entries (`vb-*`, `held_out`, `measurement`) are rejected at index build time (`BuildEmbeddingIndex`), at index load time (`LoadEmbeddingIndex`), and during retrieval construction (`NewRetriever`).
3. **Fail-open guarantee:** Hard per-request timeouts, transport errors, missing/stale indexes, or monthly budget cap hits fall back immediately to local deterministic 384-dim retrieval. Retrieval never fails a review.

## Privacy & Data Minimization

- **Index side (`build-embed-index`):** Embeds only Veriforge's own curated production bug-bank pattern text (`Entry.EmbeddingText()`). No customer repositories or held-out benchmarks are embedded.
- **Query side (`VERIFORGE_BUGBANK_0G_EMBED_ENABLED=true`):** Before sending a query to the 0G embedding endpoint (`qwen3-embedding-8b`, 4096-dim), `MinimizeDiffForEmbedding` extracts only changed diff hunks and declaration signatures, strips credentials/tokens/PEM keys via `RedactSecretsForExternalQuery`, and caps total query length at 6,000 runes.
- **Feature-flag default:** All external retrieval layers default to **OFF** (`false`). Enabling any layer requires explicit operator opt-in after held-out evaluation passes.

## List-Price Cost Guard

All external retrieval layers share a thread-safe monthly `CostGuard` priced strictly at published **LIST** rates:

- `qwen3-embedding-8b`: `$0.01 / 1M` tokens
- `qwen3-embedding-0.6b`: `$0.005 / 1M` tokens
- `0gm-2.0`: `$2.00 / 1M` input, `$12.00 / 1M` output, `$3.00 / 1M` memory write/renewal

Configuration environment variables:

| Variable | Default | Purpose |
| --- | --- | --- |
| `VERIFORGE_BUGBANK_0G_EMBED_ENABLED` | `false` | Master flag for 0G neural embedding recall |
| `VERIFORGE_BUGBANK_0G_BASE_URL` | `https://router-api.0g.ai/v1` | OpenAI-compatible 0G router base URL |
| `VERIFORGE_BUGBANK_0G_EMBED_MODEL` | `qwen3-embedding-8b` | Embedding model identifier |
| `VERIFORGE_BUGBANK_0G_EMBED_INDEX_PATH` | *(derived from model under `<dataset>/bugbank-index/<model>.vfidx`)* | Packed `VFIDX001` binary index path |
| `VERIFORGE_BUGBANK_0G_EMBED_TIMEOUT_MS` | `6000` | Per-query hard timeout in milliseconds |
| `VERIFORGE_BUGBANK_0G_EMBED_MIN_SIMILARITY` | `0.45` | Cosine similarity floor for 0G recall |
| `VERIFORGE_BUGBANK_0G_EMBED_TOPK` | `50` | Candidate pool size recalled before rerank/cap |
| `VERIFORGE_BUGBANK_0G_AUTO_INDEX` | `true` | Automatically run fail-open background incremental indexing when the coverage guard detects uncovered production entries |
| `VERIFORGE_BUGBANK_0G_AUTO_INDEX_TIMEOUT_MS` | `300000` | Overall timeout in milliseconds for one background auto-index run |
| `VERIFORGE_BUGBANK_0G_AUTO_INDEX_BATCH_TIMEOUT_MS` | `30000` | Per-batch HTTP timeout in milliseconds for background auto-indexing |
| `VERIFORGE_BUGBANK_0G_API_KEY_FILE` | *(empty)* | Preferred mode-600 key file path (never logged) |
| `VERIFORGE_RETRIEVAL_MONTHLY_BUDGET_USD` | `5.00` | Hard monthly list-price cap (`0` = kill switch) |
| `VERIFORGE_RETRIEVAL_ALERT_RATIO` | `0.80` | Emit alert log once spend reaches 80% of cap |
| `VERIFORGE_RETRIEVAL_COST_LEDGER_PATH` | `/var/lib/veriforge/eval-dataset/bugbank-index/cost-ledger.json` | Atomic persisted monthly spend ledger |

## Building the Production Index

```bash
veriforge-platform build-embed-index \
  --model qwen3-embedding-8b \
  --api-key-file /root/.config/0g-router/api-key \
  --ledger /var/lib/veriforge/eval-dataset/bugbank-index/cost-ledger.json \
  --output /var/lib/veriforge/eval-dataset/bugbank-index/qwen3-embedding-8b.vfidx
```

By default `--incremental=true` reuses vectors for unchanged pattern hashes so subsequent bank waves only embed newly added or edited patterns.

When `VERIFORGE_BUGBANK_0G_EMBED_ENABLED=true` and `VERIFORGE_BUGBANK_0G_AUTO_INDEX=true` (default), the platform also triggers a single-flight, file-locked background incremental indexing job whenever startup or a production-bank refresh detects uncovered entries (`covered < total`), atomically updates the `.vfidx` file under the shared monthly `CostGuard`, and hot-swaps the active retriever to full coverage. Any indexing error, lock contention, timeout, or budget cap hit fails open so reviews continue uninterrupted via the coverage guard and local recall. Manual `.vfidx` rebuilds on disk are likewise hot-reloaded without restarting the platform container.

## Local Cross-Encoder & Hybrid Reranking (Lane 2)

- **Zero-Cost IDF-BM25 Hybrid RRF Reranker (Default ON when 0G embedding is enabled):** Controlled by `VERIFORGE_BUGBANK_HYBRID_RERANK_ENABLED=true`. Reorders top-50 `0g-embed` candidates in `<1 ms` (`$0`, zero external calls) by fusing 4096-dim semantic cosine rank with IDF-weighted code-symbol/API-token overlap (`trigger`, `guard_missing`, `root_cause`) via Reciprocal Rank Fusion, labelling hints `0g-embed+hybrid`. Preserves original cosine similarity scores and adds +8.3 pts Recall@5 on the 4,730-pattern bank with zero regressions.

`Qwen3-Reranker-0.6B` (Apache-2.0, Q8_0 GGUF ~610 MB) runs locally via `ghcr.io/ggml-org/llama.cpp:server` on the internal `platform_net` Docker network (no host port exposure, no internet egress). It sits behind the `bugbank.Reranker` Go interface so a hosted 0G reranker API can swap in later without redesign. Local reranking has zero per-call API cost and is therefore not metered by `CostGuard` (if a paid remote reranker endpoint is configured later via `VERIFORGE_BUGBANK_RERANK_URL`, meter it separately or disable via `VERIFORGE_BUGBANK_RERANK_ENABLED=false`).

- **Default OFF & Model Provisioning:** `VERIFORGE_BUGBANK_RERANK_ENABLED=false` is the default. To enable local reranking on a host, first place `qwen3-reranker-0.6b-q8_0.gguf` (from `ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF`, Apache-2.0) in `${VERIFORGE_MODELS_DIR:-/var/lib/veriforge/models}/qwen3-reranker-0.6b-q8_0.gguf`, then set `VERIFORGE_BUGBANK_RERANK_ENABLED=true` in the staging environment and start Compose with `--profile reranker`.
- **Pipeline:** Recalls up to `VERIFORGE_BUGBANK_RERANK_MAX_CANDIDATES` (default `50`) from the upstream embedder, scores them locally against the minimized diff query, filters below `VERIFORGE_BUGBANK_RERANK_MIN_SCORE` (`0.05`), and selects the top-5 bounded hints labelled `0g-embed+rerank` or `local+rerank`.
- **Fail-open:** Any timeout (`VERIFORGE_BUGBANK_RERANK_TIMEOUT_MS`, default `30000`), HTTP error, redirect, or empty score list falls back immediately to the upstream embedding recall order.

## 0GM-2.0 Cross-Session Memory Layer (Lane 3)

`0GM-2.0` provides optional cross-session pattern memory (`VERIFORGE_BUGBANK_0GM_ENABLED=false`, default OFF) priced strictly at LIST rates (`$2/1M` input, `$12/1M` output, `$3/1M` memory write/renewal) under the shared worker-scoped `CostGuard`.

- **Zero customer code:** `sync-0gm-memory` writes ONLY adjudicated compressed production Bug Bank patterns (~78 tokens each), rejecting any held-out or measurement entries. Runtime recall sends ONLY language names, fixed allowlisted structural concept tags (e.g., `mutex`, `digest`, `cors`), and already-recalled Bug Bank class names — never customer source lines, identifiers, paths, or literals.
- **Batched compaction writes:** `sync-0gm-memory` batches patterns at ~70,000 tokens per flush to cross 0GM-2.0's 65,536-token `auto_compact` threshold, records `memory_id` and 30-day renewal dates in `0gm-sync-state.json`, and supports `--dry-run`.
- **Merge & Precision Gate:** Recalled IDs are verified against the deterministic local production bank (`r.byID`), merged after top-5 capped at `MaxInjectedEntries`/`MaxInjectedTokens`, and labelled `0gm-2.0` in metadata and logs.


