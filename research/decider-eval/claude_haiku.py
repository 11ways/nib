"""The Jev-excerpt pipeline with Haiku through `claude -p` on the user's subscription, plus the fixed cost of a trivial prompt.

Usage: python3 -I claude_haiku.py OUT.jsonl. Runs claude in an empty scratch directory with no tools, no MCP servers, no settings sources and
no session persistence, so it writes no project files.
"""
import gzip
import json
import os
import re
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
os.environ.setdefault("OPENROUTER_API_KEY", "unused")
os.environ["SUMMARY_EXCERPT"] = os.path.join(HERE, "results", "w25.jsonl")
sys.path.insert(0, HERE)
import summarize  # noqa: E402

CWD = "/tmp/deval/claude-cwd"
BASE = ["claude", "-p", "--model", "haiku", "--tools", "", "--output-format", "json", "--no-session-persistence", "--strict-mcp-config",
        "--setting-sources", "", "--disable-slash-commands"]


def run(system, text):
    started = time.time()
    proc = subprocess.run(BASE + ["--system-prompt", system], input=text, capture_output=True, text=True, cwd=CWD, timeout=600)
    wall = time.time() - started
    try:
        out = json.loads(proc.stdout)
    except ValueError:
        return {"error": (proc.stdout + proc.stderr)[:500]}, {}, wall
    return out, out.get("usage") or {}, wall


def main():
    os.makedirs(CWD, exist_ok=True)
    out = open(sys.argv[1], "a")
    for i in range(5):
        result, usage, wall = run("Answer in one word.", "Say ok")
        out.write(json.dumps({"trivial": i, "wall": round(wall, 2), "duration_ms": result.get("duration_ms"), "api_ms": result.get("duration_api_ms"),
                              "cost_usd": result.get("total_cost_usd"), "usage": usage}) + "\n")
    cases = {c["name"]: c for c in json.load(open(os.path.join(HERE, "cases", "cases.json")))}
    names = [n for n, c in cases.items() if not c.get("count") and n not in {"go-test-v-huge", "type-errors", "failing-test", "systemd-units"}]
    for n in names:
        case = cases[n]
        text = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", gzip.open(os.path.join(HERE, "cases", case["file"])).read().decode("utf-8", "replace"))
        lines = text.split("\n")
        if lines[-1] == "":
            lines.pop()
        facts = {"purpose": case["purpose"], "command": case["command"], "exit": case["exit"], "lines": len(lines)}
        keep = summarize.excerpt(n, len(lines))
        body = "\n".join(f"{k}: {lines[k - 1][:summarize.ROW_CHARS]}" if k else "[lines left out]" for k in summarize.with_gaps(keep))
        system = summarize.PROMPTS["grounded"].format(**facts) + (
            "\nOnly an excerpt is shown: the start, the end, and the passages a relevance model judged most likely to matter, each with "
            "its real line number. Lines not shown exist; do not guess what they hold.")
        result, usage, wall = run(system, body)
        content = re.sub(r"^```(json)?|```$", "", (result.get("result") or "").strip()).strip()
        try:
            answer = json.loads(content)
        except ValueError:
            answer = {"error": result.get("error") or "not JSON", "raw": content[:1000]}
        row = summarize.score(case, lines, answer) | {"case": n, "label": "claude-p-haiku-jev", "wall": round(wall, 2),
                                                       "duration_ms": result.get("duration_ms"), "api_ms": result.get("duration_api_ms"),
                                                       "cost_usd": result.get("total_cost_usd"), "usage": usage, "shown_lines": len(keep),
                                                       "answer": answer}
        out.write(json.dumps(row) + "\n")
        out.flush()
        print(f"{n:20} inside {row['inside']}/{row['needed']} wall {wall:.1f}s api {result.get('duration_api_ms')}ms", flush=True)


main()
