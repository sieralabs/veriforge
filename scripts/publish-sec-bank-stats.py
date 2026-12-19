#!/usr/bin/env python3
"""Publish aggregate-only security bank stats for the Veriforge public UI.

Reads the private sec-bank pipeline stats file and writes a counts-only,
HMAC-SHA256 signed snapshot to the platform dataset volume. No pattern
contents, seeds, identifiers, or extractable data ever leave the private
bank: only totals, category/provenance aggregates, wave counts, index
coverage, and a timestamp.

Usage:
  publish-sec-bank-stats.py [--stats PATH] [--out PATH] [--key-file PATH]

Defaults match the droplet layout. Run from cron every few minutes so the
UI numbers track new waves without manual edits.
"""
import argparse
import hashlib
import hmac
import json
import os
import sys
import tempfile
from collections import OrderedDict
from datetime import datetime, timezone


def sorted_map(m):
    return OrderedDict((k, int(m[k])) for k in sorted(m or {}))


def build_snapshot(stats, updated_at):
    embedding = stats.get("embedding") or {}
    waves = [
        OrderedDict(
            wave=int(w["wave"]),
            curated=int(w["curated"]),
            total_after=int(w["total_after"]),
        )
        for w in (stats.get("waves") or [])
    ]
    security = OrderedDict(
        bank="security",
        total=int(stats["total"]),
        by_category=sorted_map(stats.get("by_category")),
        by_author_kind=sorted_map(stats.get("by_author_kind")),
        by_source_type=sorted_map(stats.get("by_source_type")),
        indexed=int(embedding.get("indexed", 0)),
        index_total=int(embedding.get("total", 0)),
        coverage=str(embedding.get("coverage", "")),
        waves=waves,
        wave_count=len(waves),
        available=False,
    )
    return OrderedDict(
        version=1,
        updated_at=updated_at,
        security=security,
        signature="",
    )


def canonical(snapshot):
    # Must byte-match Go json.Marshal of secBankSnapshot with empty signature:
    # struct field order, map keys sorted, no spaces.
    return json.dumps(snapshot, separators=(",", ":"), ensure_ascii=False).encode()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--stats", default=os.environ.get("SEC_BANK_STATS", "/root/sec-bank/data/stats.json"))
    ap.add_argument(
        "--out",
        default=os.environ.get(
            "SEC_BANK_SNAPSHOT_OUT",
            "/var/lib/veriforge/eval-dataset/bank-stats/sec-bank.json",
        ),
    )
    ap.add_argument(
        "--key-file",
        default=os.environ.get(
            "SEC_BANK_STATS_HMAC_KEY_FILE",
            "/var/lib/veriforge/eval-dataset/bank-stats/hmac.key",
        ),
    )
    args = ap.parse_args()

    with open(args.stats) as fh:
        stats = json.load(fh)
    total = int(stats["total"])
    cat_sum = sum(int(v) for v in (stats.get("by_category") or {}).values())
    if cat_sum and cat_sum != total:
        print(f"refusing: category sum {cat_sum} != total {total}", file=sys.stderr)
        return 1

    updated_at = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    snapshot = build_snapshot(stats, updated_at)

    key = b""
    if args.key_file and os.path.exists(args.key_file):
        with open(args.key_file, "rb") as fh:
            key = fh.read().strip()
    if key:
        snapshot["signature"] = hmac.new(key, canonical(snapshot), hashlib.sha256).hexdigest()

    os.makedirs(os.path.dirname(args.out), exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=os.path.dirname(args.out), suffix=".tmp")
    try:
        with os.fdopen(fd, "w") as fh:
            json.dump(snapshot, fh, indent=2)
            fh.write("\n")
        os.chmod(tmp, 0o644)
        os.replace(tmp, args.out)
    except BaseException:
        if os.path.exists(tmp):
            os.unlink(tmp)
        raise
    print(f"published sec bank aggregates: total={total} waves={snapshot['security']['wave_count']} -> {args.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
