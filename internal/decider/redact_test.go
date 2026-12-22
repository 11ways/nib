package decider

import (
	"strings"
	"testing"
	"time"
)

func TestTheLedgerHoldsNoTextThatLooksLikeASecret(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlLXBhcnQ"
	for sent, want := range map[string]string{
		"curl -H 'Authorization: Bearer tok_SECRET123' https://x.test":                          "curl -H 'Authorization: Bearer [redacted]' https://x.test",
		"curl -H 'Authorization: Basic dXNlcjpwYXNz' x":                                         "curl -H 'Authorization: Basic [redacted]' x",
		"export NIB_DECIDER_KEY=abcdefgh12 && go test ./...":                                    "export NIB_DECIDER_KEY=[redacted] && go test ./...",
		`API_TOKEN="two words here" make deploy`:                                                "API_TOKEN=[redacted] make deploy",
		`jq '{"apiKey": "abcd1234efgh"}' < in.json`:                                             `jq '{"apiKey": [redacted]}' < in.json`,
		"login --user me --password hunter2hunter2 -v":                                          "login --user me --password [redacted] -v",
		"curl -H 'X-Api-Key: 0123456789abcdef' x":                                               "curl -H 'X-Api-Key: [redacted]' x",
		"psql postgres://app:s3cr3t@db/app -c 'select 1'":                                       "psql postgres://app:[redacted]@db/app -c 'select 1'",
		"echo sk-or-v1-0123456789abcdef0123456789abcdef":                                        "echo [redacted]",
		"git clone https://ghp_0123456789abcdefghijABCDEFGHIJ012345@github.com/a/b":             "git clone https://[redacted]@github.com/a/b",
		"aws --profile x AKIAIOSFODNN7EXAMPLE":                                                  "aws --profile x [redacted]",
		"decode " + jwt + " now":                                                                "decode [redacted] now",
		"check aB3dE6gH9jK2mN5pQ8sT1vW4yZ7bC0eF":                                                "check [redacted]",
		"cat <<E\n-----BEGIN RSA PRIVATE KEY-----\nMIIE\nx/y\n-----END RSA PRIVATE KEY-----\nE": "cat <<E\n[redacted]\nE",
	} {
		if got := redacted(sent); got != want {
			t.Errorf("%q\n got %q\nwant %q", sent, got, want)
		}
	}
	// What a reader of the ledger needs to see stays: names of variables, hashes, ids, paths and short option values.
	for _, kept := range []string{
		`curl -H "Authorization: Bearer $OPENROUTER_API_KEY" https://x.test`,
		"KEY=$(cat key) ./run --token \"$TOKEN\"",
		"sort -t, --key=2,3 in.csv",
		"git show 0123456789abcdef0123456789abcdef01234567",
		"ls /run/user/1000/nib/11111111-2222-3333-4444-555555555555.log",
		"go test ./internal/nibash -run TestNibashRunsEveryScriptAsBashDoes2",
		"grep -rn 'apiKey' src | head -5",
		"rg 'token: ' docs",
	} {
		if got := redacted(kept); got != kept {
			t.Errorf("%q became %q", kept, got)
		}
	}
}

func TestEveryTextOfALedgerEventIsRedacted(t *testing.T) {
	path := t.TempDir() + "/models.jsonl"
	secret := "sk-or-v1-0123456789abcdef0123456789abcdef"
	Ledger{path}.record(Event{Call: CallRules, Command: "echo " + secret, Purpose: "use " + secret, Expect: secret, Failure: "m: no key " + secret}, time.Now())
	events, err := ReadLedger(path)
	if err != nil || len(events) != 1 {
		t.Fatalf("%v %v", events, err)
	}
	if e := events[0]; strings.Contains(e.Command+e.Purpose+e.Expect+e.Failure, "0123") || e.Command != "echo "+Redacted {
		t.Fatalf("recorded %+v", e)
	}
}
