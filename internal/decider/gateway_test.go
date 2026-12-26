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
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAGatewayIsAskedWithItsOwnKeyAlone(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, ".config", "nib")
	auth := filepath.Join(home, ".local", "share", "opencode")
	for _, dir := range []string{config, auth} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(config, "openrouter-key"), "sk-or-file\n")
	write(filepath.Join(auth, "auth.json"), `{"openrouter":{"type":"api","key":"sk-or-opencode"}}`)
	vars := map[string]string{"NIB_DECIDER": "openrouter", "NIB_DECIDER_SUMMARY": "openrouter/deepseek/flash", "HOME": home,
		"NIB_DECIDER_GATEWAY": "https://thoth.example/v1/", "OPENROUTER_API_KEY": "sk-or-shared"}
	_, err := Parse(env(vars))
	if !errors.Is(err, ErrNoKey) || !strings.Contains(err.Error(), "a key for thoth.example") || !strings.Contains(err.Error(), "gateway-key") ||
		strings.Contains(err.Error(), "OPENROUTER_API_KEY") {
		t.Fatalf("a key of OpenRouter's is none for a gateway: %v", err)
	}
	write(filepath.Join(config, "gateway-key"), "sk-thoth-file\n")
	c, err := Parse(env(vars))
	if err != nil || c.Key != "sk-thoth-file" || c.URL != "https://thoth.example/v1/systemone" || c.SummaryURL != "https://thoth.example/v1/chat/completions" ||
		c.Service() != "thoth.example" {
		t.Fatalf("%+v %v", c, err)
	}
	delete(vars, "NIB_DECIDER_GATEWAY")
	if c, err = Parse(env(vars)); err != nil || c.Key != "sk-or-shared" || c.URL != DefaultURL || c.SummaryURL != DefaultSummaryURL || c.Service() != "OpenRouter" {
		t.Fatalf("without a gateway nothing changes: %+v %v", c, err)
	}
	for _, bad := range []string{"thoth.example/v1", "http://thoth.example/v1", "https://user:pw@thoth.example/v1", "https://thoth.example/v1?a=b", "ftp://thoth.example"} {
		if _, err := checkGateway(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	for _, good := range []string{"http://localhost:8090/v1", "http://127.0.0.1:8090/v1", "http://[::1]:8090/v1"} {
		if got, err := checkGateway(good); err != nil || got != good {
			t.Errorf("%q: %q %v", good, got, err)
		}
	}
}

// gatewayServer is a fake gateway answering decisions and chats, whose requests it hands to seen.
func gatewayServer(t *testing.T, seen func(r *http.Request, body map[string]any), answer func(w http.ResponseWriter, path string)) Config {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		seen(r, body)
		answer(w, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	c, err := Parse(env(map[string]string{"NIB_DECIDER": "openrouter", "NIB_DECIDER_MODEL": "openrouter/typesafe/jev-1.14", "NIB_DECIDER_KEY": "sk-thoth",
		"NIB_DECIDER_SUMMARY": "openrouter/deepseek/flash", "NIB_DECIDER_GATEWAY": server.URL + "/v1", "NIB_DECIDER_LEDGER": "off"}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAGatewayIsToldToKeepNoTextsAndItsCostCounts(t *testing.T) {
	cost := "0.0125 USD"
	var providers []map[string]any
	c := gatewayServer(t, func(r *http.Request, body map[string]any) {
		if r.Header.Get("X-Thoth-No-Store") != "1" || r.Header.Get("Authorization") != "Bearer sk-thoth" {
			t.Errorf("%s: %v", r.URL.Path, r.Header)
		}
		providers = append(providers, body["provider"].(map[string]any))
	}, func(w http.ResponseWriter, path string) {
		w.Header().Set("X-Thoth-Cost", cost)
		if path == "/v1/systemone" {
			io.WriteString(w, `{"model":"m","answers":{"r0":{"type":"noul","noul":0.9}},"usage":{"input_tokens":10}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"summary\":\"All fine.\",\"ranges\":[]}"}}],"usage":{"prompt_tokens":20,"cost":0.5}}`)
	})
	verdict := newOpenRouter(c).Breaks(context.Background(), RuleQuestion{Command: "make", Rules: []string{"Do not run make."}})
	if verdict.Failure != "" || len(verdict.Broken) != 1 || verdict.Usage.Cost != 0.0125 {
		t.Fatalf("%+v", verdict)
	}
	got := c.Summarizer().Summarize(context.Background(), SummaryInput{Command: "make", Purpose: "p", Log: []string{"ok"}, Excerpt: []int{1}})
	if got.Failure != "" || got.Usage.Cost != 0.0125 {
		t.Fatalf("what the gateway settled counts, not what the body states: %+v", got)
	}
	// A cost the gateway cannot tell, or in another currency, leaves what the body states.
	for _, cost = range []string{"unknown", "0.0125 EUR", "0.0125"} {
		if got = c.Summarizer().Summarize(context.Background(), SummaryInput{Command: "make", Purpose: "p", Log: []string{"ok"}, Excerpt: []int{1}}); got.Usage.Cost != 0.5 {
			t.Fatalf("%s: %+v", cost, got)
		}
	}
	// Every request keeps the promise of no retention; a summary goes to the cheapest host that gives it.
	for i, want := range []any{nil, "price"} {
		if p := providers[i]; p["zdr"] != true || p["data_collection"] != "deny" || p["sort"] != want {
			t.Fatalf("request %d: %v", i, p)
		}
	}
}

func TestASpentLimitOfAGatewayRestsTheModel(t *testing.T) {
	requests, wait := 0, "40000"
	c := gatewayServer(t, func(*http.Request, map[string]any) { requests++ }, func(w http.ResponseWriter, _ string) {
		w.Header().Set("Retry-After", wait)
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"The day's limit is spent."}}`)
	})
	o := newOpenRouter(c)
	q := RuleQuestion{Command: "make", Rules: []string{"Do not run make."}}
	first, second := o.Breaks(context.Background(), q), o.Breaks(context.Background(), q)
	if requests != 1 || !strings.Contains(first.Failure, "127.0.0.1") || !strings.Contains(first.Failure, "429: The day's limit is spent") ||
		!strings.HasPrefix(second.Failure, "not asked again yet after ") {
		t.Fatalf("%d requests: %q, %q", requests, first.Failure, second.Failure)
	}
	if troubles := o.Troubles(); len(troubles) != 1 {
		t.Fatalf("%+v", troubles)
	}
	// A burst's short wait is tried again and rests nothing.
	requests, wait = 0, "0"
	o = newOpenRouter(c)
	o.Breaks(context.Background(), q)
	if o.Breaks(context.Background(), q); requests != 4 || len(o.Troubles()) != 0 {
		t.Fatalf("%d requests, %+v", requests, o.Troubles())
	}
}

func TestAGatewaySaysWhichModelsItsKeyMayUse(t *testing.T) {
	status, body := 200, `{"data":[{"id":"openrouter/typesafe/jev-1.14"}],"straight_from":[]}`
	c := gatewayServer(t, func(r *http.Request, _ map[string]any) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-thoth" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
	}, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	missing, unlisted, err := c.NotOffered(context.Background())
	if err != nil || !slices.Equal(missing, []string{"openrouter/deepseek/flash"}) || len(unlisted) != 0 {
		t.Fatalf("%v %v", missing, err)
	}
	body = `{"data":[],"straight_from":[{"prefix":"openrouter/","pattern":"*"}]}`
	if missing, unlisted, err = c.NotOffered(context.Background()); err != nil || len(missing) != 0 ||
		!slices.Equal(unlisted, []string{"openrouter/typesafe/jev-1.14", "openrouter/deepseek/flash"}) {
		t.Fatalf("%v %v %v", missing, unlisted, err)
	}
	body = `{}`
	if _, _, err = c.NotOffered(context.Background()); err == nil {
		t.Fatal("an answer without models is no answer")
	}
	status, body = 401, `{"error":{"message":"Unknown key."}}`
	var refused KeyRefused
	if _, _, err = c.NotOffered(context.Background()); !errors.As(err, &refused) || !strings.HasSuffix(err.Error(), " 401: Unknown key") {
		t.Fatalf("a refused key: %v", err)
	}
}

func TestAnotherServicesRefusalsAreForgotten(t *testing.T) {
	old := Event{Time: time.Now().Add(-time.Hour), Call: CallDecider, Asked: []string{"m"}, Failure: "OpenRouter 403: Key limit exceeded"}
	c := Config{Kind: OpenRouter, Key: "k", Models: []string{"m"}, URL: "http://127.0.0.1:1/", Timeout: time.Second, Ledger: ledgerOf(t, old)}
	if got := newOpenRouter(c).Troubles(); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	c.Gateway = "https://thoth.example/v1"
	if got := newOpenRouter(c).Troubles(); len(got) != 0 {
		t.Fatalf("OpenRouter's refusal says nothing of the gateway: %+v", got)
	}
}
