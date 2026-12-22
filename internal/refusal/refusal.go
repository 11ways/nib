// Package refusal keeps the log of the calls nib's own tools refused: the tool, the reason, the call's shape and how the agent's next call
// of that tool went, never the data, so what agents trip over, and whether the refusal helped them, can be counted.
package refusal

import (
	"time"

	"github.com/11ways/nib/internal/statelog"
)

// File is the log's name in nib's state folder; past Limit bytes it rolls over.
const (
	File  = "refusals.jsonl"
	Limit = 4 << 20
)

// How the next call of the tool went.
const (
	Served  = "served"
	Refused = "refused"
)

// Event is one refused call.
type Event struct {
	Time time.Time `json:"time"`
	Tool string    `json:"tool"`
	// Reason is the refusal's first line with every word that is not one of nib's own as ... (Reason).
	Reason string `json:"reason"`
	// Form is the call's shape: its arguments' names, its selectors and a patch's operations, with their text left out (Form).
	Form string `json:"form"`
	// Next is how the same agent's next call of the tool went, "" when none came while nib ran. Changed are the parts of the call it changed
	// (Changed), none for the same call sent again, and Between nib's other tools the agent called before it, each once, in order.
	Next    string   `json:"next,omitempty"`
	Changed []string `json:"changed,omitempty"`
	Between []string `json:"between,omitempty"`
	// Subagent is whether a subagent made the call.
	Subagent  bool   `json:"subagent,omitempty"`
	Directory string `json:"directory,omitempty"`
}

// Default is the log NIB_REFUSAL_LOG names: unset, the file in nib's state folder; "off", none.
func Default(getenv func(string) string) string {
	return statelog.Path(getenv, "NIB_REFUSAL_LOG", File)
}

// Record appends events to the log at path, "" for none.
func Record(path string, events []Event) { statelog.Append(path, Limit, events...) }

// Read is every event in the log at path, the part it rolled over from included, oldest first.
func Read(path string) ([]Event, error) {
	return statelog.Read(path, func(e Event) bool { return e.Tool != "" })
}
