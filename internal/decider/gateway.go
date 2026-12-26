package decider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// checkGateway is the base URL of a gateway without its last slash: https, or http to this machine alone, since every request carries
// nib's key and program output.
func checkGateway(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	at, err := url.Parse(value)
	if err != nil || at.Host == "" || at.User != nil || at.RawQuery != "" || at.Fragment != "" ||
		at.Scheme != "https" && !(at.Scheme == "http" && loopback(at.Hostname())) {
		return "", fmt.Errorf("NIB_DECIDER_GATEWAY is %q; give the gateway's base URL, such as https://HOST/v1", value)
	}
	return strings.TrimRight(value, "/"), nil
}

func loopback(host string) bool { return host == "localhost" || net.ParseIP(host).IsLoopback() }

// Service names who answers nib's requests, in failures and checks: OpenRouter, or the host of the gateway in its place.
func (c Config) Service() string {
	if at, err := url.Parse(c.Gateway); err == nil && at.Host != "" {
		return at.Host
	}
	return "OpenRouter"
}

// newRequest is a POST of body with nib's key. Thoth keeps the texts of requests in its log unless a request says not to, and nib's hold
// program output, so to a gateway each says so; what it counts of them stays.
func (c Config) newRequest(ctx context.Context, to string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Title", "nib")
	if c.Gateway != "" {
		req.Header.Set("X-Thoth-No-Store", "1")
	}
	return req, nil
}

// costOf is what an answer cost: what the gateway says it settled, a number of dollars such as "0.0012 USD", when it does, else what the
// answer's body states.
func costOf(resp *http.Response, stated float64) float64 {
	amount, dollars := strings.CutSuffix(strings.TrimSpace(resp.Header.Get("X-Thoth-Cost")), " USD")
	if cost, err := strconv.ParseFloat(amount, 64); dollars && err == nil && cost >= 0 && !math.IsInf(cost, 0) {
		return cost
	}
	return stated
}

// retryAfter is how long an answer asks to be left alone; ok is false when it does not say so in seconds.
func retryAfter(resp *http.Response) (wait time.Duration, ok bool) {
	seconds, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || seconds < 0 {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// get reads from at with nib's key; a KeyRefused error is a refusal of the key itself.
func (c Config) get(ctx context.Context, at *url.URL) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.Key)
	client := c.Client
	if client == nil {
		client = &http.Client{}
	}
	resp, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%s did not answer", at.Host)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("%s did not answer whole", at.Host)
	}
	if resp.StatusCode != http.StatusOK {
		why := refusal(c.Service(), resp.StatusCode, body)
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, KeyRefused(why)
		}
		return nil, errors.New(why)
	}
	return body, nil
}

// asked are the models nib asks over the network, each once: its decision models and its chat model summarizers.
func (c Config) asked() []string {
	var models []string
	if c.Kind == OpenRouter {
		models = slices.Clone(c.Models)
	}
	for _, e := range c.Summary {
		if e.Program == "" && !slices.Contains(models, e.Model) {
			models = append(models, e.Model)
		}
	}
	return models
}

// NotOffered asks the gateway what nib's key may use and returns the models nib is set up with that are not among it, and apart from
// them those it does not list but lets the key pick straight from a provider's list: only asking for one tells whether it is served.
func (c Config) NotOffered(ctx context.Context) (missing, unlisted []string, err error) {
	at, err := url.Parse(c.Gateway + "/models")
	if err != nil {
		return nil, nil, err
	}
	body, err := c.get(ctx, at)
	if err != nil {
		return nil, nil, err
	}
	var offer struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Straight []struct {
			Prefix string `json:"prefix"`
		} `json:"straight_from"`
	}
	if json.Unmarshal(body, &offer) != nil || offer.Data == nil && offer.Straight == nil {
		return nil, nil, fmt.Errorf("%s lists no models", at.Host)
	}
	for _, model := range c.asked() {
		listed, picked := false, false
		for _, m := range offer.Data {
			listed = listed || m.ID == model
		}
		for _, s := range offer.Straight {
			picked = picked || s.Prefix != "" && strings.HasPrefix(model, s.Prefix)
		}
		switch {
		case listed:
		case picked:
			unlisted = append(unlisted, model)
		default:
			missing = append(missing, model)
		}
	}
	return missing, unlisted, nil
}
