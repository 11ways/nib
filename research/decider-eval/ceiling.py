"""For each picker in a TestEval results file: in how many of the 19 excerpt cases the excerpt itself holds every needed line, and its size."""
import gzip
import json
import os
import re
import sys
from statistics import median

os.environ.setdefault("OPENROUTER_API_KEY", "unused")
os.environ["SUMMARY_EXCERPT"] = sys.argv[1]
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
cases = {c["name"]: c for c in json.load(open(os.path.join(HERE, "cases", "cases.json")))}
names = [n for n, c in cases.items() if not c.get("count") and n not in {"go-test-v-huge", "type-errors", "failing-test", "systemd-units"}]
for picker in sys.argv[2:]:
    os.environ["SUMMARY_EXCERPT_ARM"] = picker
    sys.modules.pop("summarize", None)
    import summarize

    held, sizes, missed = 0, [], []
    for n in names:
        c = cases[n]
        text = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", gzip.open(os.path.join(HERE, "cases", c["file"])).read().decode("utf-8", "replace"))
        lines = text.split("\n")
        if lines[-1] == "":
            lines.pop()
        keep = set(summarize.excerpt(n, len(lines)))
        sizes.append(len(keep))
        patterns = [re.compile(p) for p in c["needs"]]
        if all(i + 1 in keep for i, line in enumerate(lines) if any(p.search(line) for p in patterns)):
            held += 1
        else:
            missed.append(n)
    print(f"{picker:36} excerpt holds every need in {held} of {len(names)}; median {median(sizes):.0f} lines; misses {missed}")
