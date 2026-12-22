package engine

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"time"
)

// oldRegexPrefix is the pattern beforeRegex stands for, which had to look at a line from its start for each slash in it.
var oldRegexPrefix = regexp.MustCompile(`(^|[(,=:\[!&|?{};]|\breturn)` + jsSpace + `*$`)

func TestBeforeRegexReadsAsItsPatternDid(t *testing.T) {
	for _, code := range []string{"", "  ", "a", "a ", "a =", "a = ", "f(", "x)", "x) ", "return", " return ", "xreturn ", "$return", "_return", "é return\u00a0", "éreturn", "a[0]", "[", "}", "a ? ", "a\ufeff", ";\u2003", "return x", "\xff ", "+"} {
		if got, want := beforeRegex(code), oldRegexPrefix.MatchString(code); got != want {
			t.Errorf("%q: %v, want %v", code, got, want)
		}
	}
}

// quick runs work and fails when it takes over limit, which each case here did by far before its time stopped growing with the square of
// its input.
func quick(t *testing.T, limit time.Duration, work func()) {
	t.Helper()
	started := time.Now()
	work()
	if took := time.Since(started); took > limit {
		t.Errorf("took %s, over %s", took, limit)
	}
}

func TestALongLineOfCodeIsScannedOnce(t *testing.T) {
	f := newFixture(t)
	f.put("bundle.js", "var a=1;"+strings.Repeat("a=b/c/d;x(/re/);", 40_000)+"\nneedle()\n")
	quick(t, 2*time.Second, func() {
		if text := f.grep(GrepArgs{Pattern: "needle|nothing"}); !strings.Contains(text, "*2:needle()") {
			t.Error(text)
		}
		f.edit("bundle.js", "PUT 2:\n+needle(1)")
	})
}

func TestALongRangeReplacedLineByLineIsCheckedInTime(t *testing.T) {
	for name, row := range map[string]func(i int) string{
		"kept but its end": func(i int) string {
			return fmt.Sprintf("    value_%d = compute_something(%d, other)", i*7919%100_003, i)
		},
		"renamed": func(i int) string {
			return fmt.Sprintf("    value_%d = calculate_something(%d, other)", i*7919%100_003, i)
		},
	} {
		const n = 8000
		var old, rows strings.Builder
		for i := range n {
			fmt.Fprintf(&old, "    value_%d = compute_something(%d, other)\n", i*7919%100_003, i)
			fmt.Fprintf(&rows, "+%s\n", row(i))
		}
		f := newFixture(t)
		written, err := f.engine.Write(f.ctx, "a.txt", old.String()+"unrelated_tail_line_here()\n", "")
		if err != nil {
			t.Fatal(err)
		}
		tag := regexp.MustCompile(`#([0-9A-F]{4})`).FindStringSubmatch(written.Text)[1]
		quick(t, 3*time.Second, func() {
			result, err := f.engine.Patch(f.ctx, fmt.Sprintf("[a.txt#%s]\nPUT 1.=%d:\n%s", tag, n+1, rows.String()))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(result.Text, `dropped line 8001, "unrelated_tail_line_here()"`) {
				t.Errorf("%s: no warning of the dropped line in\n%s", name, result.Text[:min(len(result.Text), 2000)])
			}
		})
	}
}

func TestTheScansOfALogLineReadAsTheirPatternsDid(t *testing.T) {
	control, numbers := regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`), regexp.MustCompile(`\d+`)
	random := rand.New(rand.NewSource(1))
	pieces := []string{"a", " ", "\t", "\n", "\r", "\x00", "\x07", "\x7f", "\x1b", "\x1b[31m", "é", "\xff", "0", "12", "345", "٣", ":", "\u0085"}
	for range 5000 {
		var line strings.Builder
		for range random.Intn(8) {
			line.WriteString(pieces[random.Intn(len(pieces))])
		}
		text := line.String()
		if got, want := PlainText(text), control.ReplaceAllString(visible(text), ""); got != want {
			t.Fatalf("PlainText(%q) = %q, want %q", text, got, want)
		}
		if got, want := MaskDigits(text), numbers.ReplaceAllString(text, "0"); got != want {
			t.Fatalf("MaskDigits(%q) = %q, want %q", text, got, want)
		}
	}
}

func BenchmarkPlainText(b *testing.B) {
	line := "2026-12-22 12:00:00.123 INFO  [worker-12] be.example.app.Service - handled request 48151623 in 42 ms"
	for b.Loop() {
		PlainText(line)
	}
}
