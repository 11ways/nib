"""Summarises results/*.jsonl from TestEval: per decider totals, then per-case misses with the score and rank of the window holding each lost line."""
import json
import sys
from collections import defaultdict

rows = [json.loads(line) for path in sys.argv[1:] for line in open(path)]
by_arm = defaultdict(list)
for r in rows:
    by_arm[(r["arm"], r["window"])].append(r)

print(f"{'decider':38} {'win':>3} {'cases ok':>9} {'needed kept':>12} {'rows':>6} {'KB':>6} {'$':>8} {'p50 ms':>7} {'max ms':>7} {'>2s':>4}")
for (arm, window), rs in sorted(by_arm.items()):
    find = [r for r in rs if not r["count"]]
    ok = sum(1 for r in find if r["kept"] == r["needed"])
    kept = sum(r["kept"] for r in find)
    needed = sum(r["needed"] for r in find)
    rowsum = sum(r["rows"] for r in find)
    kb = sum(r["bytes"] for r in find) / 1024
    cost = sum(r["cost"] for r in rs)
    live = sorted(r["ms"] for r in rs if r["requests"] > 0)
    p50 = live[len(live) // 2] if live else 0
    mx = live[-1] if live else 0
    slow = sum(1 for m in live if m > 2000)
    print(f"{arm:38} {window:>3} {ok:>4} of {len(find):<3} {kept:>4} of {needed:<5} {rowsum:>6} {kb:>6.0f} {cost:>8.4f} {p50:>7} {mx:>7} {slow:>4}")

print()
for (arm, window), rs in sorted(by_arm.items()):
    for r in rs:
        if r["count"] or r["kept"] == r["needed"]:
            continue
        notes = []
        if r.get("picks"):
            # Keyword hits ride along as one-row picks; rank only the model's windows.
            ranked = sorted((p for p in r["picks"] if p["End"] > p["Start"] or r["window"] == 1), key=lambda p: -p["Score"])
            for line in r["lost"][:3]:
                for i, p in enumerate(ranked):
                    if p["Start"] <= line <= p["End"]:
                        notes.append(f"line {line}: window score {p['Score']:.2f}, rank {i + 1} of {len(ranked)}")
                        break
                else:
                    notes.append(f"line {line}: not judged")
        print(f"{arm} w{window} {r['case']}: kept {r['kept']} of {r['needed']} {r.get('failure', '')} {'; '.join(notes)}")
