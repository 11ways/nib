package decider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// KeyState is what OpenRouter says of the key nib sends: what it has spent, its own limit and what is left of that, both nil for a key
// without one, and how often the limit starts over ("" for never).
type KeyState struct {
	Usage     float64  `json:"usage"`
	Limit     *float64 `json:"limit"`
	Remaining *float64 `json:"limit_remaining"`
	Reset     string   `json:"limit_reset"`
}

// KeyRefused is OpenRouter's refusal of the key itself, in its words.
type KeyRefused string

func (r KeyRefused) Error() string { return string(r) }

// KeyState asks OpenRouter, or what stands at NIB_DECIDER_URL in its place, about the key.
func (c Config) KeyState(ctx context.Context) (KeyState, error) {
	base := c.URL
	if c.Kind != OpenRouter {
		base = c.SummaryURL
	}
	at, err := url.Parse(base)
	if err != nil {
		return KeyState{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, (&url.URL{Scheme: at.Scheme, Host: at.Host, Path: "/api/v1/key"}).String(), nil)
	if err != nil {
		return KeyState{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.Key)
	client := c.Client
	if client == nil {
		client = &http.Client{}
	}
	resp, err := client.Do(request)
	if err != nil {
		return KeyState{}, fmt.Errorf("%s did not answer", at.Host)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return KeyState{}, fmt.Errorf("%s did not answer whole", at.Host)
	}
	if resp.StatusCode != http.StatusOK {
		why := refusal(resp.StatusCode, body)
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return KeyState{}, KeyRefused(why)
		}
		return KeyState{}, errors.New(why)
	}
	var answer struct {
		Data *KeyState `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Data == nil {
		return KeyState{}, fmt.Errorf("%s says nothing of the key", at.Host)
	}
	return *answer.Data, nil
}

// Silence is a run of questions no model answered: since when, how many, and the last failure.
type Silence struct {
	Since time.Time
	Count int
	Why   string
}

// Unanswered is the run of calls of these kinds at the end of events that no model answered; ok is false when the last one was answered, or
// none was made.
func Unanswered(events []Event, calls ...string) (silence Silence, ok bool) {
	for _, e := range events {
		if !slices.Contains(calls, e.Call) || len(e.Asked) == 0 {
			continue
		}
		if e.Who != "" {
			silence = Silence{}
			continue
		}
		if silence.Count == 0 {
			silence.Since = e.Time
		}
		silence.Count++
		silence.Why = e.Failure
	}
	return silence, silence.Count > 0
}
