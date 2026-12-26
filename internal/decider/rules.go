package decider

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RuleJudge says which plain-language rules a command breaks; the OpenRouter decider is one, keywords are not.
type RuleJudge interface {
	Breaks(ctx context.Context, q RuleQuestion) RuleVerdict
}

// RuleQuestion is a command about to run and the rules that may forbid it; Programs are the programs nib parsed it to run. Purpose is the
// call's description, for the ledger alone: what an agent says of a command changes nothing about what it does, and the same command under
// another description is the same question, answered from the cache.
type RuleQuestion struct {
	Command   string
	Programs  []string
	Purpose   string
	Directory string
	Rules     []string
}

// RuleVerdict is which rules a command breaks, by index; Failure says why no model judged them, and then Broken is empty.
type RuleVerdict struct {
	Broken  []int
	Who     string
	Failure string
	Usage   Usage
}

// ruleState is what a rules request tells the model: the command, the programs it runs, where, and the rules by id.
type ruleState struct {
	Command   string   `json:"command"`
	Programs  []string `json:"programs,omitempty"`
	Directory string   `json:"directory,omitempty"`
	Rules     ordered  `json:"rules"`
}

type ruleRequest struct {
	Model     string    `json:"model"`
	Provider  provider  `json:"provider"`
	State     ruleState `json:"state"`
	Questions ordered   `json:"questions"`
}

// ruleQuestion asks whether running the command breaks one rule; a program's name in a path or an argument would otherwise pass for
// running it.
func ruleQuestion(id string) noul {
	return noul{"noul", fmt.Sprintf("Does running `command` break the rule in `rules.%s`? `programs` are the programs it runs; a program named only in a path or an argument does not run.", id), criteria{
		"Running the command does what the rule forbids, or does it in the way the rule says not to.",
		"The command does not do what the rule is about, or does it the way the rule allows.",
	}}
}

// Breaks asks the models in order which rules q's command breaks; a rule counts as broken from RuleThreshold on.
func (o *openRouter) Breaks(ctx context.Context, q RuleQuestion) RuleVerdict {
	if len(q.Rules) == 0 {
		return RuleVerdict{}
	}
	started := time.Now()
	deadline, cancel := context.WithTimeout(ctx, o.config.Timeout)
	defer cancel()
	state := ruleState{Command: q.Command, Programs: q.Programs, Directory: q.Directory}
	var questions ordered
	var ids []string
	for i, rule := range q.Rules {
		id := "r" + strconv.Itoa(i)
		ids = append(ids, id)
		state.Rules = append(state.Rules, field{id, rule})
		questions = append(questions, field{id, ruleQuestion(id)})
	}
	event := Event{Call: CallRules, Command: q.Command, Purpose: q.Purpose, Directory: q.Directory, Rules: q.Rules}
	var verdict RuleVerdict
	var failures []string
	for _, model := range o.config.Models {
		event.Asked = append(event.Asked, model)
		failure := o.resting(model)
		if failure == "" {
			end := o.begin(CallRules, model)
			got := o.ask(deadline, model, ruleRequest{Model: model, Provider: private, State: state, Questions: questions}, ids)
			end()
			verdict.Usage.add(got.usage)
			if failure = got.failure; failure == "" {
				for i, id := range ids {
					event.Scores = append(event.Scores, got.answers[id])
					if got.answers[id] >= RuleThreshold {
						verdict.Broken = append(verdict.Broken, i)
					}
				}
				verdict.Who = model
				verdict.Usage.Elapsed = time.Since(started)
				event.Who, event.Broken, event.Failure = model, verdict.Broken, strings.Join(failures, "; ")
				event.usage(verdict.Usage)
				o.ledger.record(event, started)
				return verdict
			}
		}
		if len(o.config.Models) > 1 {
			failure = model + " failed: " + failure
		}
		failures = append(failures, failure)
		if deadline.Err() != nil {
			break
		}
	}
	verdict.Failure = strings.Join(failures, "; ")
	verdict.Usage.Elapsed = time.Since(started)
	event.Failure = verdict.Failure
	event.usage(verdict.Usage)
	o.ledger.record(event, started)
	return verdict
}
