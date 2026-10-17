"""Per decision model on a TestEval results file: cut find cases fully kept, count cases judged whole, find cases wrongly judged whole, misses."""
import json
import sys
from collections import defaultdict

UNCUT = {"type-errors", "failing-test", "systemd-units"}
WHOLE = 0.7
arms = defaultdict(list)
for line in open(sys.argv[1]):
    r = json.loads(line)
    if r.get("picks") is not None or r["arm"] not in ("fixed", "keywords"):
        arms[r["arm"]].append(r)
for arm, rs in sorted(arms.items()):
    find = [r for r in rs if not r["count"] and r["case"] not in UNCUT]
    counts = [r for r in rs if r["count"]]
    kept = [r for r in find if r["kept"] == r["needed"]]
    misses = [r["case"] for r in find if r["kept"] < r["needed"]]
    whole_ok = sum(1 for r in counts if r.get("whole", 0) >= WHOLE)
    whole_bad = [r["case"] for r in find if r.get("whole", 0) >= WHOLE]
    print(f"{arm:36} kept {len(kept):2} of {len(find)}; count cases judged whole {whole_ok} of {len(counts)}; "
          f"find cases judged whole {whole_bad or 'none'}; misses {misses}")
