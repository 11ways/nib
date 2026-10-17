#!/usr/bin/env bash
# Runs the grounded summary prompt over the 19 cut find cases (go-test-v-huge left out: it needs 15 chunked requests) for each model and
# reasoning setting, one results/models/LABEL.jsonl each. Needs OPENROUTER_API_KEY. Usage: runs.sh [label...]
set -u
cd "$(dirname "$0")"
mkdir -p results/models
CASES=$(jq -r '.[] | select(.count != true) | .name' cases/cases.json | grep -v -x -E 'go-test-v-huge|type-errors|failing-test|systemd-units')
declare -A MODEL REASONING
MODEL[ds-default]=deepseek/deepseek-v4.1-flash-1017
MODEL[ds-off]=deepseek/deepseek-v4.1-flash-1017;       REASONING[ds-off]='{"enabled": false}'
MODEL[ds-low]=deepseek/deepseek-v4.1-flash-1017;       REASONING[ds-low]='{"effort": "low"}'
MODEL[ds-max1k]=deepseek/deepseek-v4.1-flash-1017;     REASONING[ds-max1k]='{"max_tokens": 1024}'
MODEL[gemini-3.1-flash-lite]=google/gemini-3.1-flash-lite
MODEL[gemini-2.5-flash-lite]=google/gemini-2.5-flash-lite
MODEL[gpt-5-nano-low]=openai/gpt-5-nano;               REASONING[gpt-5-nano-low]='{"effort": "low"}'
MODEL[mistral-small-3.2]=mistralai/mistral-small-3.2-24b-instruct
# meta-llama/llama-4-scout has no endpoint that serves requests with data collection denied.
MODEL[gpt-4.1-nano]=openai/gpt-4.1-nano
MODEL[gpt-5-nano-minimal]=openai/gpt-5-nano;           REASONING[gpt-5-nano-minimal]='{"effort": "minimal"}'
MODEL[gpt-oss-120b-low]=openai/gpt-oss-120b;           REASONING[gpt-oss-120b-low]='{"effort": "low"}'
MODEL[mercury-2.5]=inception/mercury-2.5
MODEL[mercury-2.5-off]=inception/mercury-2.5;         REASONING[mercury-2.5-off]='{"enabled": false}'
MODEL[haiku-5.5-batch]=anthropic/claude-haiku-5.5:batch
MODEL[haiku-5.5]=anthropic/claude-haiku-5.5
# scaledown/summarize takes no response_format, so it is asked for JSON in words only.
MODEL[scaledown-summarize]=scaledown/summarize
labels=${@:-${!MODEL[@]}}
for label in $labels; do
	# LABEL-jev sends the model only the start, the end and Jev's best windows from results/w25.jsonl.
	base=${label%-jev}
	excerpt=
	[ "$base" != "$label" ] && excerpt=$PWD/results/w25.jsonl
	noformat=
	[ "$base" = scaledown-summarize ] && noformat=1
	(SUMMARY_MODEL=${MODEL[$base]} SUMMARY_REASONING=${REASONING[$base]:-} SUMMARY_LABEL=$label SUMMARY_EXCERPT=$excerpt SUMMARY_NO_FORMAT=$noformat \
		python3 -I -u summarize.py grounded "results/models/$label.jsonl" $CASES >"results/models/$label.log" 2>&1
	echo "$label done: \$$(jq -s 'map(.cost)|add' "results/models/$label.jsonl")") &
done
wait
