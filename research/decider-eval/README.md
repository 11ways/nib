# Decider and summary evaluation (research branch only)

Measures how well nibash's deciders keep the lines an agent needs from long output, and whether a cheap chat model can summarize such output honestly. Nothing here changes nib's behavior; the one code change, `windowRows` as a variable with `decider.SetWindowRows`, exists so the window size can be tried.

## Files

- `cases/cases.json` and `cases/*.out.gz`: 27 outputs with the lines each needs (`needs`, regexes on color-stripped lines). 6 are nib's existing captures; 21 are real commands run by `generate.sh`, some on scratch copies with one injected fault. `count: true` marks cases whose description needs every line.
- `generate.sh`: makes the 21 new outputs again (they depend on this machine's repos, module cache and packages, so they will differ elsewhere).
- `internal/nibash/research_eval_test.go` (`TestEval`): renders each case through nibash's real sink and cut with fixed, keywords and each model, one JSON line per case and decider.
- `answers/`: recorded decision-model answers, so `TestEval` reruns offline for free.
- `results/`: `w25.jsonl` and `w10-live.jsonl` (decider runs at 25 and 10 rows per window), `summary-*.jsonl` (summary runs).
- `report.py`, `scores.py`: tables from the decider results. `summarize.py`: the summary experiment.

## Running

```sh
# offline, from recorded answers
NIB_EVAL_CASES=$PWD/research/decider-eval/cases NIB_EVAL_ANSWERS=$PWD/research/decider-eval/answers \
  NIB_EVAL_MODELS=typesafe/jev-1.14,perplexity/pplx-decider-flash-v1.2 NIB_EVAL_OUT=/tmp/eval.jsonl \
  go test ./internal/nibash -run TestEval -v
python3 -I research/decider-eval/report.py /tmp/eval.jsonl
```

Add `NIB_EVAL_LIVE=1 NIB_DECIDER_KEY=...` to ask OpenRouter for answers not recorded yet, and `NIB_EVAL_WINDOW=10` for another window size. A cached rerun reports no cost or latency; keep the first live run's file for those.

`summarize.py VARIANT OUT.jsonl` needs `OPENROUTER_API_KEY`; variants are `plain` and `grounded`.

`go test` runs in the package directory, so every path given to `TestEval` must be absolute.

## Live numbers (2026-10-17)

Cost and latency from the first live runs, which cached reruns do not repeat. Latency is the wall time of one decision, all its requests in parallel; nibash gives up after 2 s by default.

| Decider | Window | Cost, 27 cases | Median | Slowest | Over 2 s |
| --- | --- | --- | --- | --- | --- |
| typesafe/jev-1.14 | 25 | $0.055 | 334 ms | 1693 ms | 0 |
| perplexity/pplx-decider-flash-v1.2 | 25 | $0.012 | 1130 ms | 2066 ms | 1 |
| typesafe/jev-1.14 | 10 | $0.059 | 635 ms | 2051 ms | 2 |
| perplexity/pplx-decider-flash-v1.2 | 10 | $0.013 | 2260 ms | 5093 ms | 15 |


## Chat models for line picking (round 2)

`runs.sh` runs the grounded prompt over the 19 cut find cases (`go-test-v-huge` left out) for each model and reasoning setting into `results/models/LABEL.jsonl`; `table.py` makes the comparison and `jev_picks.py` measures how many lines Jev's best windows need. A `-jev` label sends only nibash's kept start (30 lines) and end (100 lines) plus Jev's best windows from `results/w25.jsonl`, each widened by 10 lines, up to 400 lines. `results/models-excerpt-v1/` is a first excerpt try with a 10-line start and 30-line end, which lost needed lines nibash always keeps.

Costs include what Google and OpenAI bill directly: the key routes those models through the user's own provider keys (BYOK), where OpenRouter's `cost` is 0 and `cost_details.upstream_inference_cost` is the real price. `anthropic/claude-haiku-5.5:batch` cannot be used on the chat completions endpoint at all; `meta-llama/llama-4-scout` has no endpoint that accepts `data_collection: deny`.

## Round 3

`results/w25-r3-live.jsonl`: Jev, inception/mercury-decide, both perplexity deciders, liquid/d1 and cloudflare/clef-flash at 25 rows (`deciders.py` summarises it). `runs-pickers.sh` runs the excerpt pipeline with each as the picker into `results/pickers/`; `ceiling.py` says how often each picker's excerpt holds every needed line. `results/mercury-probe/` compares Mercury-2.5's reasoning settings on three cases. `claude_haiku.py` runs the Jev excerpts through `claude -p --model haiku` on the subscription into `results/claude-p-haiku.jsonl`, with five trivial prompts first to measure its fixed cost.

## Caveats

- The needs are the author's judgment of which lines answer each description; the injected faults make that unambiguous for the test cases, less so for the git and listing ones.
- `go-test-v-huge` had its three NUL bytes replaced by spaces: fed to the sink in one piece a NUL makes the whole output one "binary output" row, while real nibash shows it as text.
- Descriptions for test runs are written the way agents write them ("Run the expand, pattern and shell tests"), not as pointed questions.
