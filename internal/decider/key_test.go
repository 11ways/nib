package decider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTheKeysStateIsAskedOfTheHostNibAsksModels(t *testing.T) {
	status, body := 200, `{"data":{"label":"sk-or-v1-abc","usage":41.5,"limit":50,"limit_remaining":8.5,"limit_reset":"weekly"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/key" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("%s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer server.Close()
	for _, c := range []Config{
		{Kind: OpenRouter, Key: "secret", URL: server.URL + "/api/alpha/decisions", SummaryURL: "http://127.0.0.1:1/"},
		{Kind: Keywords, Key: "secret", URL: "http://127.0.0.1:1/", SummaryURL: server.URL + "/api/v1/chat/completions"},
	} {
		state, err := c.KeyState(context.Background())
		if err != nil || state.Usage != 41.5 || *state.Limit != 50 || *state.Remaining != 8.5 || state.Reset != "weekly" {
			t.Fatalf("%s: %+v %v", c.Kind, state, err)
		}
	}
	c := Config{Kind: OpenRouter, Key: "secret", URL: server.URL}
	body = `{"data":{"usage":3,"limit":null,"limit_remaining":null,"limit_reset":null}}`
	if state, err := c.KeyState(context.Background()); err != nil || state.Limit != nil || state.Remaining != nil || state.Reset != "" {
		t.Fatalf("a key without a limit: %+v %v", state, err)
	}
	status, body = 401, `{"error":{"message":"User not found."}}`
	var refused KeyRefused
	if _, err := c.KeyState(context.Background()); !errors.As(err, &refused) || err.Error() != "OpenRouter 401: User not found" {
		t.Fatalf("a refused key: %v", err)
	}
	status, body = 502, "bad gateway"
	if _, err := c.KeyState(context.Background()); err == nil || errors.As(err, &refused) {
		t.Fatalf("a failing host says nothing of the key: %v", err)
	}
	status, body = 200, "{}"
	if _, err := c.KeyState(context.Background()); err == nil {
		t.Fatal("an answer without the key's data is no answer")
	}
	c.URL = "http://127.0.0.1:1/"
	if _, err := c.KeyState(context.Background()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("no answer: %v", err)
	}
}

// ledgerOf writes events as a ledger and returns its path.
func ledgerOf(t *testing.T, events ...Event) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), LedgerFile)
	var lines strings.Builder
	for _, e := range events {
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(append(data, '\n'))
	}
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestANewProcessKnowsTheRefusalsTheLedgerEndsWith(t *testing.T) {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d).Truncate(time.Second) }
	both := []string{"a/one", "b/two"}
	const spent = "OpenRouter 403: Key limit exceeded"
	asked := func(when time.Duration, who, failure string) Event {
		return Event{Time: ago(when), Call: CallDecider, Asked: both, Who: who, Failure: failure}
	}
	refusedBoth := "a/one failed: not asked again yet after " + spent + "; b/two failed: " + spent
	open := func(events ...Event) *openRouter {
		return newOpenRouter(Config{Kind: OpenRouter, Key: "key", Models: both, URL: "http://127.0.0.1:1/", Timeout: time.Second, Ledger: ledgerOf(t, events...)})
	}
	o := open(asked(5*time.Hour, "b/two", "a/one failed: timeout after 30 s"), asked(3*time.Hour, "", refusedBoth), asked(time.Hour, "", refusedBoth))
	got := o.Troubles()
	if len(got) != 2 || got[0].Model != "a/one" || got[1].Model != "b/two" || got[0].Why != spent || got[1].Why != spent || !got[0].Since.Equal(ago(3*time.Hour)) {
		t.Fatalf("troubles %+v", got)
	}
	// Another process's refusal rests no model: the key may have been topped up since.
	if why := o.resting("a/one"); why != "" {
		t.Fatalf("a/one rests: %s", why)
	}
	if got := open(asked(3*time.Hour, "", refusedBoth), asked(time.Hour, "b/two", "a/one failed: "+spent)).Troubles(); len(got) != 1 || got[0].Model != "a/one" {
		t.Fatalf("an answer ends a model's trouble: %+v", got)
	}
	if got := open(asked(8*24*time.Hour, "", refusedBoth)).Troubles(); len(got) != 0 {
		t.Fatalf("a refusal of over a week ago is forgotten: %+v", got)
	}
	if got := open(asked(time.Hour, "", "a/one failed: timeout after 30 s; b/two failed: OpenRouter 500")).Troubles(); len(got) != 0 {
		t.Fatalf("a failure is no refusal: %+v", got)
	}
	// A summary's refusals are the summarizer's.
	if got := open(Event{Time: ago(time.Hour), Call: CallSummary, Asked: []string{"a/one"}, Failure: spent}).Troubles(); len(got) != 0 {
		t.Fatalf("troubles %+v", got)
	}
}

func TestTheTailOfALedgerSkipsTheLineItCuts(t *testing.T) {
	path := ledgerOf(t, Event{Call: CallDecider, Command: strings.Repeat("x", 500)}, Event{Call: CallRules, Command: "make"})
	if got := (Ledger{path}).tail(300); len(got) != 1 || got[0].Command != "make" {
		t.Fatalf("%+v", got)
	}
	if got := (Ledger{path}).tail(1 << 20); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestUnansweredIsTheRunOfFailuresAtTheEnd(t *testing.T) {
	at := func(minute int) time.Time { return time.Date(2026, 11, 22, 3, minute, 0, 0, time.UTC) }
	events := []Event{
		{Time: at(1), Call: CallDecider, Asked: []string{"m"}, Failure: "timeout"},
		{Time: at(2), Call: CallDecider, Asked: []string{"m"}, Who: "m"},
		{Time: at(3), Call: CallRules, Asked: []string{"m"}, Failure: "OpenRouter 402"},
		{Time: at(4), Call: CallSummary, Asked: []string{"s"}, Who: "s"},
		{Time: at(5), Call: CallDecider, Asked: []string{"m"}, Failure: "OpenRouter 403"},
	}
	got, ok := Unanswered(events, CallDecider, CallRules)
	if !ok || got != (Silence{at(3), 2, "OpenRouter 403"}) {
		t.Fatalf("%+v %v", got, ok)
	}
	if got, ok := Unanswered(events, CallSummary); ok {
		t.Fatalf("%+v", got)
	}
	if _, ok := Unanswered(nil, CallDecider); ok {
		t.Fatal("nothing asked is no silence")
	}
}
