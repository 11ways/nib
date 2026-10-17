"""Pairs the long nibash logs in /run/user/1000/nib with the call that made them and what the agent did next, from Claude Code transcripts."""
import glob
import json
import os
import re
import sys

LOGS = "/run/user/1000/nib"
ROOTS = glob.glob("/home/skerit/projects/claude-configs/*/claude/projects") + [os.path.expanduser("~/.claude/projects")]
PATH = re.compile(r"/run/user/1000/nib/(\d+-(?:output|job)-\d+\.log)")

long_logs = {}
for name in os.listdir(LOGS):
    p = os.path.join(LOGS, name)
    try:
        with open(p, errors="replace") as f:
            n = sum(1 for _ in f)
    except OSError:
        continue
    if n > 300:
        long_logs[name] = n

found = {}
for root in ROOTS:
    for path in glob.glob(os.path.join(root, "**", "*.jsonl"), recursive=True):
        try:
            text = open(path, errors="replace").read()
        except OSError:
            continue
        if "/run/user/1000/nib/" not in text:
            continue
        lines = text.splitlines()
        uses = {}
        for i, raw in enumerate(lines):
            try:
                rec = json.loads(raw)
            except ValueError:
                continue
            msg = rec.get("message") or {}
            content = msg.get("content")
            if not isinstance(content, list):
                continue
            for part in content:
                if part.get("type") == "tool_use" and part.get("name", "").endswith("nibash"):
                    uses[part["id"]] = (part.get("input") or {}, i)
                if part.get("type") == "tool_result" and part.get("tool_use_id") in uses:
                    body = part.get("content")
                    if isinstance(body, list):
                        body = "\n".join(c.get("text", "") for c in body if isinstance(c, dict))
                    body = body or ""
                    for m in PATH.finditer(body):
                        name = m.group(1)
                        if name not in long_logs or name in found:
                            continue
                        inp, _ = uses[part["tool_use_id"]]
                        # The agent's next few tool calls show which lines it went after.
                        nxt = []
                        for raw2 in lines[i + 1 : i + 40]:
                            try:
                                r2 = json.loads(raw2)
                            except ValueError:
                                continue
                            c2 = (r2.get("message") or {}).get("content")
                            if isinstance(c2, list):
                                for p2 in c2:
                                    if p2.get("type") == "tool_use":
                                        nxt.append({"tool": p2.get("name"), "input": p2.get("input")})
                            if len(nxt) >= 3:
                                break
                        found[name] = {
                            "log": name,
                            "lines": long_logs[name],
                            "command": inp.get("command", ""),
                            "description": inp.get("description", ""),
                            "transcript": path,
                            "shown": body[:6000],
                            "next": nxt,
                        }

json.dump(sorted(found.values(), key=lambda r: -r["lines"]), sys.stdout, indent=1)
