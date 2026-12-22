package decider

import (
	"fmt"
	"time"

	"github.com/11ways/nib/internal/statelog"
)

// The calls a decider or summarizer makes of a model, as an Observer hears of them and the ledger records them.
const (
	CallDecider = "decider"
	CallRules   = "rules"
	CallSummary = "summary"
)

// LedgerFile is the ledger's name in nib's state folder; past ledgerLimit bytes it rolls over, so it holds the last 8 to 16 MiB, some
// weeks of busy use. commandChars caps the command an event quotes, which may carry a whole file in a heredoc.
const (
	LedgerFile   = "models.jsonl"
	ledgerLimit  = 8 << 20
	commandChars = 4000
)

// Event is one decision, rule verdict or summary as the ledger keeps it: what was asked, who answered, what it cost and what came of it.
// It holds no program output, only its size and what the model made of it, and no text that looks like a secret (redacted).
type Event struct {
	Time time.Time `json:"time"`
	Call string    `json:"call"`
	// Who is the model or summary entry that answered; empty when none did.
	Who string `json:"who,omitempty"`
	// Asked are the models or entries asked, in order, the failed ones included.
	Asked []string `json:"asked"`
	// Failure is why no model answered, or, beside Who, why the ones asked before it gave no answer.
	Failure     string  `json:"failure,omitempty"`
	Requests    int     `json:"requests"`
	Cached      int     `json:"cached,omitempty"`
	InputTokens int     `json:"input_tokens,omitempty"`
	Cost        float64 `json:"cost,omitempty"`
	Millis      int64   `json:"ms"`
	Command     string  `json:"command"`
	Purpose     string  `json:"purpose,omitempty"`
	Expect      string  `json:"expect,omitempty"`
	Exit        int     `json:"exit,omitempty"`
	TimedOut    bool    `json:"timed_out,omitempty"`
	// Rows, Windows and Picked are a decision's candidate rows, the windows judged and those that reached PickThreshold; Whole is how sure
	// the model was that the purpose needs every line, when it was asked.
	Rows    int      `json:"rows,omitempty"`
	Windows int      `json:"windows,omitempty"`
	Picked  int      `json:"picked,omitempty"`
	Whole   *float64 `json:"whole,omitempty"`
	// Directory, Rules, Scores and Broken are a rule verdict's: where the command runs, the vague rules asked of it, the score of each and
	// the indexes of those that reached RuleThreshold, which refused the command.
	Directory string    `json:"directory,omitempty"`
	Rules     []string  `json:"rules,omitempty"`
	Scores    []float64 `json:"scores,omitempty"`
	Broken    []int     `json:"broken,omitempty"`
	// LogLines, ReadLines, Ranges, Dropped and Chars are a summary's: the log's lines, those the summarizer read, the ranges it pointed at
	// that held, those that did not, and the length of its text.
	LogLines  int `json:"log_lines,omitempty"`
	ReadLines int `json:"read_lines,omitempty"`
	Ranges    int `json:"ranges,omitempty"`
	Dropped   int `json:"dropped,omitempty"`
	Chars     int `json:"chars,omitempty"`
}

// Ledger is a file of events, one JSON line each, appended to by every nib process; the zero value records nothing.
type Ledger struct{ path string }

// DefaultLedger is the ledger NIB_DECIDER_LEDGER names: unset, the file in nib's state folder; "off", none.
func DefaultLedger(getenv func(string) string) string {
	return statelog.Path(getenv, "NIB_DECIDER_LEDGER", LedgerFile)
}

// record appends e, stamped with the time now, without what looks like a secret in the texts it quotes.
func (l Ledger) record(e Event, started time.Time) {
	if l.path == "" {
		return
	}
	e.Time = time.Now().UTC()
	e.Millis = time.Since(started).Milliseconds()
	for _, text := range []*string{&e.Command, &e.Purpose, &e.Expect, &e.Failure} {
		*text = redacted(*text)
	}
	if command := []rune(e.Command); len(command) > commandChars {
		e.Command = fmt.Sprintf("%s... (%d more characters)", string(command[:commandChars]), len(command)-commandChars)
	}
	statelog.Append(l.path, ledgerLimit, e)
}

// usage puts u's counts into e.
func (e *Event) usage(u Usage) {
	e.Requests, e.Cached, e.InputTokens, e.Cost = u.Requests, u.Cached, u.InputTokens, u.Cost
}

// isEvent tells an event from any other line of JSON.
func isEvent(e Event) bool { return e.Call != "" }

// ReadLedger is every event in the ledger at path, the part it rolled over from included, oldest first; a missing file has none.
func ReadLedger(path string) ([]Event, error) { return statelog.Read(path, isEvent) }

// LedgerSize is how many bytes the ledger at path holds, the part it rolled over from included.
func LedgerSize(path string) int64 { return statelog.Size(path) }

// tail is the events in the last bytes of the ledger; none when it cannot be read.
func (l Ledger) tail(bytes int64) []Event {
	if l.path == "" {
		return nil
	}
	return statelog.Tail(l.path, bytes, isEvent)
}
