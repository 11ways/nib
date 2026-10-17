"""One row per results/models/*.jsonl run: coverage, range sizes, evidence, latency, cost, tokens and failures."""
import glob
import json
import os
import sys
from statistics import median

HERE = os.path.dirname(os.path.abspath(__file__))
print(f"{'run':26} {'covered':>8} {'1st ok':>6} {'med lines':>9} {'evid ok':>8} {'med s':>6} {'max s':>6} {'cost $':>7} {'in tok':>8} {'reason tok':>10} {'fail':>4}")
for path in sorted(glob.glob(os.path.join(HERE, "results", sys.argv[1] if len(sys.argv) > 1 else "models", "*.jsonl"))):
    rs = [json.loads(line) for line in open(path)]
    if not rs:
        continue
    failed = [r for r in rs if r["answer"].get("error")]
    covered = sum(1 for r in rs if r["needed"] and r["inside"] == r["needed"])
    first = sum(1 for r in rs if r["first_hit"] == 1)
    lines = median(r["range_lines"] for r in rs)
    ev_ok = sum(r["evidence_ok"] for r in rs)
    ev_all = ev_ok + sum(r["evidence_bad"] for r in rs)
    secs = [r["seconds"] for r in rs if not r["answer"].get("error")] or [0]
    cost = sum(r["cost"] for r in rs)
    tokens = sum(r["tokens"] for r in rs)
    reasoning = sum(r.get("reasoning", 0) for r in rs)
    label = os.path.basename(path)[:-6]
    print(f"{label:26} {covered:>3} of {len(rs):<3} {first:>6} {lines:>9.0f} {ev_ok:>3} of {ev_all:<3} {median(secs):>6.1f} {max(secs):>6.1f} {cost:>7.3f} "
          f"{tokens:>8} {reasoning:>10} {len(failed):>4}")
