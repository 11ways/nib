// Package fallback keeps the log of what nibash's own commands hand to a real program, by the form and the reason, never the data, so the
// forms worth implementing next can be counted.
package fallback

import (
	"time"

	"github.com/11ways/nib/internal/statelog"
)

// File is the log's name in nib's state folder; past Limit bytes it rolls over.
const (
	File  = "fallbacks.jsonl"
	Limit = 4 << 20
)

// The kinds of fallback: a form nib's own lacks, one bash would report an error for, and one whose output depends on the locale or the
// machine in a way nib does not follow.
const (
	Missing = "missing"
	Error   = "error"
	Machine = "machine"
)

// Event is one form a call handed to a real program, Count times.
type Event struct {
	Time    time.Time `json:"time"`
	Command string    `json:"command"`
	Kind    string    `json:"kind"`
	Reason  string    `json:"reason"`
	// Form is the call's shape: its options, and its operands with their text left out.
	Form      string `json:"form"`
	Count     int    `json:"count"`
	Directory string `json:"directory,omitempty"`
}

// Default is the log NIB_FALLBACK_LOG names: unset, the file in nib's state folder; "off", none.
func Default(getenv func(string) string) string {
	return statelog.Path(getenv, "NIB_FALLBACK_LOG", File)
}

// Record appends events to the log at path, "" for none.
func Record(path string, events []Event) { statelog.Append(path, Limit, events...) }

// Read is every event in the log at path, the part it rolled over from included, oldest first.
func Read(path string) ([]Event, error) {
	return statelog.Read(path, func(e Event) bool { return e.Command != "" })
}
