"""Asks a chat model on OpenRouter for a summary and the most relevant line ranges of each cut case, and scores the answers.

Usage: OPENROUTER_API_KEY=... python3 -I summarize.py VARIANT OUT.jsonl [case...]
Outputs over CHUNK_CHARS are judged in chunks (map), whose notes one more request turns into the answer (reduce).
"""
import concurrent.futures
import gzip
import json
import os
import re
import sys
import time
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
MODEL = os.environ.get("SUMMARY_MODEL", "deepseek/deepseek-v4.1-flash-1017")
# SUMMARY_REASONING is OpenRouter's reasoning parameter as JSON, such as {"enabled": false} or {"effort": "low"}; unset sends none.
REASONING = json.loads(os.environ["SUMMARY_REASONING"]) if os.environ.get("SUMMARY_REASONING") else None
LABEL = os.environ.get("SUMMARY_LABEL", "")
URL = "https://openrouter.ai/api/v1/chat/completions"
KEY = os.environ["OPENROUTER_API_KEY"]
ROW_CHARS = 300
CHUNK_CHARS = 400_000
BUDGET_LINES, BUDGET_BYTES = 400, 30 * 1024

PROMPTS = {
    "plain": """You condense the output of a shell command for a coding agent that ran it.
The agent gave this description of why it ran the command: {purpose}
Command: {command}
Exit status: {exit}
Output: {lines} lines, numbered below.

Answer with JSON only: {{"summary": "...", "ranges": [[first, last], ...]}}
summary: at most 3 sentences on what the output shows that matters for the description.
ranges: up to 5 line ranges of the output that matter most for the description, most important first, each at most 30 lines.""",
    "grounded": """You condense the output of a shell command for a coding agent that ran it. The agent will read only your answer and the lines you point at, so a wrong statement costs it a wrong fix.
The agent gave this description of why it ran the command: {purpose}
Command: {command}
Exit status (from the shell, always true): {exit}
Output: {lines} lines, numbered below.

Answer with JSON only: {{"summary": "...", "evidence": [{{"line": N, "text": "..."}}], "ranges": [[first, last], ...], "needs_whole": false}}
summary: at most 3 sentences. State only what the numbered lines show; never guess causes the output does not show. If the description asks to count or list everything, give the count you found and set needs_whole to true.
evidence: the 1 to 3 lines your summary rests on, each copied exactly with its line number.
ranges: up to 5 line ranges that matter most for the description, most important first, each at most 30 lines.""",
}

MAP_PROMPT = """You read one part of a long shell command output for a coding agent.
The agent's description of why it ran the command: {purpose}
Command: {command}
Exit status: {exit}
This part holds lines {first} to {last} of {lines}, numbered below.

Answer with JSON only: {{"notes": "...", "ranges": [[first, last], ...]}}
notes: at most 2 sentences on anything in this part that matters for the description, or "nothing" if nothing does.
ranges: up to 3 line ranges in this part that matter most, each at most 30 lines; [] if nothing matters."""

REDUCE_PROMPT = """You condense a long shell command output for a coding agent. Others read it in parts; their notes and line ranges follow.
The agent's description: {purpose}
Command: {command}
Exit status: {exit}
Output: {lines} lines.

Part notes:
{notes}

Answer with JSON only: {{"summary": "...", "ranges": [[first, last], ...]}}
summary: at most 3 sentences. ranges: up to 5 of the given ranges that matter most, most important first."""


def ask(prompt, text):
    request = {
        "model": MODEL,
        "messages": [{"role": "system", "content": prompt}, {"role": "user", "content": text}],
        "response_format": {"type": "json_object"},
        "temperature": 0,
        "usage": {"include": True},
        "provider": {"data_collection": "deny"},
    }
    if os.environ.get("SUMMARY_NO_FORMAT"):
        del request["response_format"]
    if REASONING is not None:
        request["reasoning"] = REASONING
    body = json.dumps(request).encode()
    req = urllib.request.Request(URL, body, {"Authorization": "Bearer " + KEY, "Content-Type": "application/json", "X-Title": "nib research"})
    started = time.time()
    failures = []
    for attempt in range(3):
        try:
            with urllib.request.urlopen(req, timeout=300) as resp:
                data = json.load(resp)
        except Exception as e:  # noqa: BLE001 - a research script retries anything twice
            data = {"error": str(e)}
        if data.get("choices"):
            break
        # OpenRouter answers a provider's timeout with a 200 whose body holds the error; those are retried like a failed request.
        failures.append(json.dumps(data.get("error", data))[:300])
        time.sleep(2)
    else:
        return {"error": " | ".join(failures)}, spent({}), time.time() - started
    usage = data.get("usage") or {}
    content = data["choices"][0]["message"]["content"] or ""
    content = re.sub(r"^```(json)?|```$", "", content.strip()).strip()
    try:
        answer = json.loads(content)
    except ValueError:
        answer = {"error": "not JSON", "raw": content[:2000]}
    return answer | ({"retries": failures} if failures else {}), spent(usage), time.time() - started


def spent(usage):
    """The usage fields this script keeps; reasoning tokens are counted inside completion tokens."""
    details = usage.get("completion_tokens_details") or {}
    # With the user's own provider key (BYOK) OpenRouter bills nothing and the provider bills upstream_inference_cost; both count here.
    upstream = (usage.get("cost_details") or {}).get("upstream_inference_cost") or 0.0 if usage.get("is_byok") else 0.0
    return {"cost": usage.get("cost", 0.0) + upstream, "byok": 1 if usage.get("is_byok") else 0, "prompt": usage.get("prompt_tokens", 0), "completion": usage.get("completion_tokens", 0),
            "reasoning": details.get("reasoning_tokens") or 0}


def add(a, b):
    return {k: a.get(k, 0) + b.get(k, 0) for k in set(a) | set(b)}


# SUMMARY_EXCERPT names a TestEval results file; the model then sees only the start, the end and the decider's best windows (see excerpt).
EXCERPT_ARM = os.environ.get("SUMMARY_EXCERPT_ARM", "typesafe/jev-1.14")
EXCERPT = {}
if os.environ.get("SUMMARY_EXCERPT"):
    for row in map(json.loads, open(os.environ["SUMMARY_EXCERPT"])):
        if row["arm"] == EXCERPT_ARM and row.get("picks"):
            EXCERPT[row["case"]] = [p for p in row["picks"] if p["End"] > p["Start"]]
else:
    EXCERPT = None
# nibash keeps 30 head and 100 tail rows whatever the decider says, so the excerpt does too.
EXCERPT_HEAD, EXCERPT_TAIL, EXCERPT_CONTEXT, EXCERPT_CAP = 30, 100, 10, 400


def excerpt(case, total):
    """The line numbers shown: the first and last lines, then the best windows widened by EXCERPT_CONTEXT, best first, up to EXCERPT_CAP."""
    keep = set(range(1, min(EXCERPT_HEAD, total) + 1)) | set(range(max(1, total - EXCERPT_TAIL + 1), total + 1))
    for w in sorted(EXCERPT.get(case, []), key=lambda p: -p["Score"]):
        if w["Score"] < 0.3:
            break
        more = set(range(max(1, w["Start"] - EXCERPT_CONTEXT), min(total, w["End"] + EXCERPT_CONTEXT) + 1)) - keep
        if len(keep) + len(more) > EXCERPT_CAP:
            continue
        keep |= more
    return sorted(keep)


def with_gaps(numbers):
    """The numbers with a 0 wherever lines are left out between them."""
    out = []
    for i, n in enumerate(numbers):
        if i and n != numbers[i - 1] + 1:
            out.append(0)
        out.append(n)
    return out


def numbered(lines, first):
    return "\n".join(f"{first + i}: {line[:ROW_CHARS]}" for i, line in enumerate(lines))


def summarize(case, variant):
    raw = gzip.open(os.path.join(HERE, "cases", case["file"])).read().decode("utf-8", "replace")
    raw = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", raw)
    lines = raw.split("\n")
    if lines and lines[-1] == "":
        lines.pop()
    facts = {"purpose": case["purpose"], "command": case["command"], "exit": case["exit"], "lines": len(lines)}
    text = numbered(lines, 1)
    prompt = PROMPTS[variant].format(**facts)
    shown = len(lines)
    if EXCERPT is not None:
        keep = excerpt(case["name"], len(lines))
        shown = len(keep)
        text = "\n".join(f"{n}: {lines[n - 1][:ROW_CHARS]}" if n else "[lines left out]" for n in with_gaps(keep))
        prompt += ("\nOnly an excerpt is shown: the start, the end, and the passages a relevance model judged most likely to matter, each with "
                   "its real line number. Lines not shown exist; do not guess what they hold.")
    usage, elapsed, requests = {}, 0.0, 0
    if len(text) <= CHUNK_CHARS:
        answer, usage, elapsed = ask(prompt, text)
        requests = 1
    else:
        parts, start, size = [], 0, 0
        for i, line in enumerate(lines):
            size += min(len(line), ROW_CHARS) + 8
            if size > CHUNK_CHARS:
                parts.append((start, i))
                start, size = i, 0
        parts.append((start, len(lines)))
        notes = []
        with concurrent.futures.ThreadPoolExecutor(8) as pool:
            futures = [pool.submit(ask, MAP_PROMPT.format(first=a + 1, last=b, **facts), numbered(lines[a:b], a + 1)) for a, b in parts]
            for (a, b), f in zip(parts, futures):
                part, u, e = f.result()
                usage, elapsed, requests = add(usage, u), max(elapsed, e), requests + 1
                notes.append(f"lines {a + 1}-{b}: {part.get('notes', '')} ranges {part.get('ranges', [])}")
        answer, u, e = ask(REDUCE_PROMPT.format(notes="\n".join(notes), **facts), "Give the JSON answer.")
        usage, elapsed, requests = add(usage, u), elapsed + e, requests + 1
    return score(case, lines, answer) | {"case": case["name"], "variant": variant, "model": MODEL, "reasoning_param": REASONING, "label": LABEL,
                                          "cost": usage.get("cost", 0.0), "tokens": usage.get("prompt", 0), "completion": usage.get("completion", 0),
                                          "reasoning": usage.get("reasoning", 0), "seconds": round(elapsed, 1), "requests": requests, "shown_lines": shown, "excerpt": EXCERPT is not None, "answer": answer}


def score(case, lines, answer):
    patterns = [re.compile(n) for n in case["needs"]]
    needed = [i + 1 for i, line in enumerate(lines) if any(p.search(line) for p in patterns)]
    ranges = []
    for r in answer.get("ranges") or []:
        try:
            a, b = int(r[0]), int(r[1])
        except (TypeError, ValueError, IndexError):
            continue
        if 1 <= a <= b <= len(lines):
            ranges.append((a, b))
    inside = [n for n in needed if any(a <= n <= b for a, b in ranges)]
    first_hit = next((i + 1 for i, (a, b) in enumerate(ranges) if any(a <= n <= b for n in needed)), None)
    evidence_ok = evidence_bad = 0
    for ev in answer.get("evidence") or []:
        try:
            n, t = int(ev["line"]), str(ev["text"]).strip()
        except (TypeError, ValueError, KeyError):
            evidence_bad += 1
            continue
        if 1 <= n <= len(lines) and t and (t in lines[n - 1] or lines[n - 1].strip() in t):
            evidence_ok += 1
        else:
            evidence_bad += 1
    return {"needed": len(needed), "inside": len(inside), "ranges": ranges, "range_lines": sum(b - a + 1 for a, b in ranges),
            "first_hit": first_hit, "evidence_ok": evidence_ok, "evidence_bad": evidence_bad, "truth_count": len(needed) if case.get("count") else None}


def main():
    variant, out = sys.argv[1], sys.argv[2]
    only = set(sys.argv[3:])
    done = {json.loads(line)["case"] for line in open(out)} if os.path.exists(out) else set()
    # type-errors, failing-test and systemd-units fit nib's budget once colors are stripped, so nib never cuts them.
    skip = {"type-errors", "failing-test", "systemd-units"} | done
    cases = [c for c in json.load(open(os.path.join(HERE, "cases", "cases.json"))) if c["name"] not in skip and (not only or c["name"] in only)]
    with concurrent.futures.ThreadPoolExecutor(6) as pool, open(out, "a") as f:
        for result in pool.map(lambda c: summarize(c, variant), cases):
            f.write(json.dumps(result) + "\n")
            f.flush()
            print(f"{result['case']:20} {variant:9} inside {result['inside']}/{result['needed']} first_hit {result['first_hit']} "
                  f"range_lines {result['range_lines']:4} evidence {result['evidence_ok']}/{result['evidence_ok'] + result['evidence_bad']} "
                  f"${result['cost']:.4f} {result['seconds']}s {result['requests']} req")


if __name__ == "__main__":
    main()
