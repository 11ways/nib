"""Per case and model: how many windows were judged, how many cleared the 0.5 pick threshold, and the whole-output score."""
import json
import sys

for path in sys.argv[1:]:
    for line in open(path):
        r = json.loads(line)
        windows = [p["Score"] for p in r.get("picks") or [] if p["End"] > p["Start"] or r["window"] == 1]
        if not windows:
            continue
        high = sum(1 for s in windows if s >= 0.5)
        ok = "ok  " if r["kept"] == r["needed"] or r["count"] else "MISS"
        print(f"{ok} {r['case']:20} {r['arm'][:14]:14} w{r['window']:<3} windows {len(windows):4} >=0.5 {high:4} max {max(windows):.2f} whole {r.get('whole', 0):.2f}")
