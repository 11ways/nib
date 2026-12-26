package decider

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// refusalRest is how long a model is left alone after a refusal that asking again at once cannot change (refused); the next question
	// after it is asked, so a key topped up works again within a session.
	refusalRest = 10 * time.Minute
	// longWait is a wait asked for with a 429 from which on it is a spent limit, as a gateway's for the day, not a burst to try again.
	longWait = time.Minute
	// refusalChars caps what of OpenRouter's own message a failure quotes.
	refusalChars = 200
)

// Trouble is a model OpenRouter refuses to answer with, why in its words, and since when this process sees it.
type Trouble struct {
	Model string
	Why   string
	Since time.Time
}

// Troubled is a decider or summarizer that knows which of its models are refused now.
type Troubled interface{ Troubles() []Trouble }

// standing is which models OpenRouter refused, and until when each is not asked again. The zero value has refused none.
type standing struct {
	mu      sync.Mutex
	refused map[string]refused
}

type refused struct {
	Trouble
	until time.Time
}

// resting is why model is not asked now; "" when it may be.
func (s *standing) resting(model string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.refused[model]; ok && time.Now().Before(r.until) {
		return "not asked again yet after " + r.Why
	}
	return ""
}

// answer notes the status a model was answered with, and why it was refused: a spent, wrong or unauthorized key, no provider of the model
// that keeps no data, or a limit that asks for a long wait (wait, 0 for none) rests it.
func (s *standing) answer(model string, status int, why string, wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rest := refusalRest
	if status == http.StatusTooManyRequests {
		if wait < longWait {
			return
		}
		// Not the whole wait: a limit raised in the meantime works again within the session.
		rest, status = min(wait, refusalRest), http.StatusForbidden
	}
	switch status {
	case http.StatusOK:
		delete(s.refused, model)
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound:
		if s.refused == nil {
			s.refused = map[string]refused{}
		}
		now := time.Now()
		since := now
		if earlier, ok := s.refused[model]; ok {
			since = earlier.Since
		}
		s.refused[model] = refused{Trouble{model, why, since}, now.Add(rest)}
	}
}

// rememberedRefusals is how much of the end of the ledger a new process reads for the refusals the last ones met, and refusalsFor how old one
// may be to still count.
const (
	rememberedRefusals = 256 << 10
	refusalsFor        = 7 * 24 * time.Hour
)

// remember takes up service's refusals at the end of the ledger, so a session that starts while a key is spent tells so before it asks
// anything. The models are asked all the same: only an answer of this process rests one.
func (s *standing) remember(ledger Ledger, service string, models []string, calls ...string) {
	events := ledger.tail(rememberedRefusals)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, model := range models {
		var last Trouble
		for _, e := range events {
			if !slices.Contains(calls, e.Call) || !slices.Contains(e.Asked, model) || time.Since(e.Time) > refusalsFor {
				continue
			}
			why := refusalOf(e.Failure, service, model, len(e.Asked) == 1)
			switch {
			case e.Who == model:
				last = Trouble{}
			case why != "" && last.Why == "":
				last = Trouble{model, why, e.Time}
			case why != "":
				last.Why = why
			}
		}
		if last.Why != "" {
			if s.refused == nil {
				s.refused = map[string]refused{}
			}
			s.refused[model] = refused{Trouble: last}
		}
	}
}

// refusalOf is service's refusal in failure, the failures of a call's models joined, that is model's; alone says it was the only one asked,
// whose failure does not name it. What another service refused before nib was set up with this one is none.
func refusalOf(failure, service, model string, alone bool) string {
	for _, part := range strings.Split(failure, "; ") {
		if rest, ok := strings.CutPrefix(part, model+" failed: "); ok {
			part = rest
		} else if rest, ok := strings.CutPrefix(part, model+": "); ok {
			part = rest
		} else if !alone {
			continue
		}
		for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound} {
			if at := strings.Index(part, fmt.Sprintf("%s %d", service, status)); at >= 0 {
				return part[at:]
			}
		}
	}
	return ""
}

// Troubles are the models refused since they last answered, by name.
func (s *standing) Troubles() []Trouble {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Trouble
	for _, r := range s.refused {
		out = append(out, r.Trouble)
	}
	slices.SortFunc(out, func(a, b Trouble) int { return cmp.Compare(a.Model, b.Model) })
	return out
}

// refusal is a failed answer in one line: who refused, its status and what it says of it, such as a key's limit.
func refusal(service string, status int, body []byte) string {
	var decoded struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &decoded)
	text := fmt.Sprintf("%s %d", service, status)
	// Failures are joined with semicolons, which nib stats parts them by, so none stays in one.
	message := []rune(strings.TrimSuffix(strings.ReplaceAll(strings.Join(strings.Fields(decoded.Error.Message), " "), ";", ","), "."))
	if len(message) > refusalChars {
		message = append(message[:refusalChars], []rune("...")...)
	}
	if len(message) > 0 {
		text += ": " + string(message)
	}
	return text
}
