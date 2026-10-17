"""How many log lines a decision model's best windows need to cover every needed line, taking windows from the highest score down.

Needed lines in the 30 head and 100 tail rows nibash always keeps need no window; a case whose needed lines no window holds is "uncovered".
Usage: python3 -I jev_picks.py results/w25.jsonl
"""
import gzip
import json
import os
import re
import sys
from statistics import median

HERE = os.path.dirname(os.path.abspath(__file__))
cases = {c["name"]: c for c in json.load(open(os.path.join(HERE, "cases", "cases.json")))}
SKIP = {"type-errors", "failing-test", "systemd-units", "go-test-v-huge"}


def needed_lines(case):
    text = gzip.open(os.path.join(HERE, "cases", case["file"])).read().decode("utf-8", "replace")
    text = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", text)
    patterns = [re.compile(n) for n in case["needs"]]
    return [i + 1 for i, line in enumerate(text.split("\n")) if any(p.search(line) for p in patterns)]


by_arm = {}
for line in open(sys.argv[1]):
    r = json.loads(line)
    case = cases[r["case"]]
    if not r.get("picks") or case.get("count") or r["case"] in SKIP:
        continue
    windows = sorted((p for p in r["picks"] if p["End"] > p["Start"]), key=lambda p: -p["Score"])
    lo, hi = windows[0]["Start"], windows[0]["End"]
    for w in windows:
        lo, hi = min(lo, w["Start"]), max(hi, w["End"])
    middle = [n for n in needed_lines(case) if lo <= n <= hi]
    used, taken, uncovered = 0, 0, False
    rest = set(middle)
    for w in windows:
        if not rest:
            break
        hit = {n for n in rest if w["Start"] <= n <= w["End"]}
        used += w["End"] - w["Start"] + 1
        taken += 1
        rest -= hit
    if rest:
        uncovered = True
    first_ok = bool(middle) and all(windows[0]["Start"] <= n <= windows[0]["End"] for n in middle)
    by_arm.setdefault(r["arm"], []).append((r["case"], len(middle), taken, used, uncovered, first_ok))

for arm, rows in by_arm.items():
    with_middle = [r for r in rows if r[1] > 0]
    print(f"{arm}: {len(rows)} cases, {len(with_middle)} with needed lines between the kept start and end")
    print(f"  top window holds them all: {sum(1 for r in with_middle if r[5])}; median lines of best windows to cover: "
          f"{median(r[3] for r in with_middle):.0f}; median windows: {median(r[2] for r in with_middle):.0f}")
    for case, n, taken, used, uncovered, first_ok in rows:
        if n:
            print(f"    {case:20} needs {n:3} in the middle; {taken:3} windows, {used:5} lines{' (all windows taken)' if uncovered else ''}")
