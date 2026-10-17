#!/usr/bin/env bash
# The excerpt pipeline with each decision model of results/w25-r3-live.jsonl as the picker and each summarizer, into
# results/pickers/SUMMARIZER@PICKER.jsonl. Needs OPENROUTER_API_KEY. Usage: runs-pickers.sh [picker...]
set -u
cd "$(dirname "$0")"
mkdir -p results/pickers
CASES=$(jq -r '.[] | select(.count != true) | .name' cases/cases.json | grep -v -x -E 'go-test-v-huge|type-errors|failing-test|systemd-units')
pickers=${@:-inception/mercury-decide perplexity/pplx-decider-flash-v1.2 perplexity/pplx-decider-v1.2 liquid/d1 cloudflare/clef-flash}
for picker in $pickers; do
	for summarizer in google/gemini-3.1-flash-lite anthropic/claude-haiku-5.5; do
		label="$(basename $summarizer)@$(basename $picker)"
		(SUMMARY_MODEL=$summarizer SUMMARY_LABEL=$label SUMMARY_EXCERPT=$PWD/results/w25-r3-live.jsonl SUMMARY_EXCERPT_ARM=$picker \
			python3 -I -u summarize.py grounded "results/pickers/$label.jsonl" $CASES >"results/pickers/$label.log" 2>&1
		echo "$label done: \$$(jq -s 'map(.cost)|add' "results/pickers/$label.jsonl")") &
	done
done
wait
