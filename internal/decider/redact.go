package decider

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
)

// Redacted stands in the ledger for text that looks like a secret.
const Redacted = "[redacted]"

// secretForms are the texts the ledger never holds, each with what of it stays: what precedes the secret, for the reader to see what it was.
// They are compiled when the first event is recorded, as nib's hook starts for every tool call and records none.
var secretForms = sync.OnceValue(func() []struct {
	form *regexp.Regexp
	kept string
} {
	const value = `("[^"\n]{8,}"|'[^'\n]{8,}'|[^\s"'$` + "`" + `<>|;&(){},]{8,})`
	return []struct {
		form *regexp.Regexp
		kept string
	}{
		// A private key in PEM.
		{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`), Redacted},
		// An Authorization header's credentials, and any bearer token.
		{regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)[A-Za-z0-9+/._~=-]{8,}`), "${1}" + Redacted},
		// The password in a URL.
		{regexp.MustCompile(`(://[^\s/:@'"]*:)[^\s/@'"$]+@`), "${1}" + Redacted + "@"},
		// The value given to a name that ends in key, token, secret, password, passwd, passphrase or credential(s): NAME=, NAME:, "name": and
		// --name VALUE.
		{regexp.MustCompile(`(?i)([\w.-]*(?:key|token|secret|password|passwd|passphrase|credentials?)["']?\s*[=:]\s*)` + value), "${1}" + Redacted},
		{regexp.MustCompile(`(?i)(--?[\w.-]*(?:key|token|secret|password|passwd|passphrase|credentials?)\s+)` + value), "${1}" + Redacted},
		// Tokens told by how they begin: OpenAI, Anthropic, OpenRouter and Stripe, GitHub, GitLab, Slack, AWS, Google, npm, Hugging Face,
		// PyPI, and JSON web tokens.
		{regexp.MustCompile(`\b(?:(?:sk|rk|pk)[-_][A-Za-z0-9_-]{16,}|gh[opusr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|` +
			`xox[a-z]-[A-Za-z0-9-]{10,}|(?:AKIA|ASIA)[A-Z0-9]{16}|AIza[A-Za-z0-9_-]{30,}|ya29\.[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{30,}|` +
			`hf_[A-Za-z0-9]{30,}|pypi-[A-Za-z0-9_-]{30,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*)?)`), Redacted},
	}
})

// longRun is a run long enough to be a random token, which random tells from a name or a hash.
var longRun = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[A-Za-z0-9_+=-]{32,}`) })

// redacted is text without what looks like a key, a token or a password.
func redacted(text string) string {
	for _, s := range secretForms() {
		text = s.form.ReplaceAllString(text, s.kept)
	}
	return longRun().ReplaceAllStringFunc(text, func(run string) string {
		if random(run) {
			return Redacted
		}
		return run
	})
}

// random is whether run reads like a generated token: small and capital letters and at least 4 digits. A hash or a UUID, in one case, does
// not, nor does the name of a test.
func random(run string) bool {
	digits := 0
	for _, r := range run {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	return digits >= 4 && strings.ToLower(run) != run && strings.ToUpper(run) != run
}
