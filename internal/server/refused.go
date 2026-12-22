package server

import (
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/11ways/nib/internal/refusal"
)

// openRefusals bounds the refusals of one tool that wait for the agent's next call of it, and betweenMost the tools kept of what it called
// before that.
const (
	openRefusals = 8
	betweenMost  = 5
)

// refusals logs the calls of nib's own tools that were refused, each once the same agent's next call of the tool ended, or as the server
// closes. The zero value logs none.
type refusals struct {
	log  string
	mu   sync.Mutex
	open []*openRefusal
}

// openRefusal is a refusal whose next call has not come.
type openRefusal struct {
	refusal.Event
	agent     string
	arguments json.RawMessage
}

// begin notes a call starting and returns what notes its end: refused is why it was, nil for one that was served, and counts is false for
// one that came to neither, cancelled or paused to ask its client. Only a refusal that ended before the call began is answered by it, as
// calls run in parallel.
func (r *refusals) begin(agent, tool, directory string, arguments json.RawMessage) (end func(refused error, counts bool)) {
	if r.log == "" {
		return func(error, bool) {}
	}
	var answered []*openRefusal
	r.mu.Lock()
	r.open = slices.DeleteFunc(r.open, func(o *openRefusal) bool {
		if o.agent != agent {
			return false
		}
		if o.Tool == tool {
			answered = append(answered, o)
			return true
		}
		if len(o.Between) < betweenMost && !slices.Contains(o.Between, tool) {
			o.Between = append(o.Between, tool)
		}
		return false
	})
	r.mu.Unlock()
	return func(refused error, counts bool) {
		if !counts {
			r.mu.Lock()
			r.open = append(answered, r.open...)
			r.mu.Unlock()
			return
		}
		var done []refusal.Event
		for _, o := range answered {
			o.Next, o.Changed = refusal.Served, refusal.Changed(o.arguments, arguments)
			if refused != nil {
				o.Next = refusal.Refused
			}
			done = append(done, o.Event)
		}
		if refused != nil {
			event := refusal.Event{Time: time.Now().UTC(), Tool: tool, Reason: refusal.Reason(refused.Error()), Form: refusal.Form(arguments), Subagent: agent != "", Directory: directory}
			r.mu.Lock()
			r.open = append(r.open, &openRefusal{event, agent, arguments})
			waiting := 0
			for i := len(r.open) - 1; i >= 0; i-- {
				if o := r.open[i]; o.agent == agent && o.Tool == tool {
					if waiting++; waiting > openRefusals {
						done = append(done, o.Event)
						r.open = slices.Delete(r.open, i, i+1)
					}
				}
			}
			r.mu.Unlock()
		}
		refusal.Record(r.log, done)
	}
}

// close logs the refusals no call followed.
func (r *refusals) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	var left []refusal.Event
	for _, o := range r.open {
		left = append(left, o.Event)
	}
	r.open = nil
	refusal.Record(r.log, left)
}
