package nibash

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestTheQuietAndCountingFormsOfGrepAndRgAreNibsOwn(t *testing.T) {
	for _, args := range [][]string{{"-q", "x"}, {"-qi", "x", "a.txt"}, {"--quiet", "x", "."}, {"-qF", "a.b"}} {
		if _, err := prepareRg("rg", args); err != nil {
			t.Errorf("rg %q: %v", args, err)
		}
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		if _, err := prepareGrep("grep", []string{"-qz", "x", "a.txt"}); err == nil {
			t.Error("a -z that BSD's grep reads otherwise must be the system's")
		}
		return
	}
	for _, args := range [][]string{{"-qz", "^A=b$", "/proc/1/environ"}, {"-lsz", "x", "a", "b"}, {"-z", "-c", "x", "a"}, {"--null-data", "-L", "x", "a"}, {"-rlz", "x"}, {"-qzP", `a\nb`, "a"}} {
		if _, err := prepareGrep("grep", args); err != nil {
			t.Errorf("grep %q: %v", args, err)
		}
	}
	// What would print a record, or read them from a pipe, stays the system's, as does a Perl $, which a last line break does not hide.
	for _, args := range [][]string{{"-z", "x", "a"}, {"-zo", "x", "a"}, {"-qz", "x"}, {"-qz", "x", "-"}, {"-lzI", "x", "a"}, {"-czm1", "x", "a"}, {"-qzP", "x$", "a"}, {"-qzxP", "x", "a"}} {
		if _, err := prepareGrep("grep", args); err == nil {
			t.Errorf("grep %q must run as the system's", args)
		}
	}
}

// TestGrepReadsNullDataAsTheSystemGrepDoes counts the records random patterns match in random texts with NULs and line breaks, by nib's
// matcher and by GNU grep. NIB_GREP_ROUNDS runs more of them.
func TestGrepReadsNullDataAsTheSystemGrepDoes(t *testing.T) {
	system, err := exec.LookPath("grep")
	if version, _ := exec.Command("grep", "--version").Output(); err != nil || runtime.GOOS != "linux" || !strings.Contains(string(version), "GNU grep") {
		t.Skip("GNU grep is not installed")
	}
	rounds, seed := 300, int64(1)
	if given, err := strconv.Atoi(os.Getenv("NIB_GREP_ROUNDS")); err == nil {
		rounds, seed = given, rand.Int63()
	}
	r := rand.New(rand.NewSource(seed))
	pick := func(from []string, most int) string {
		var out strings.Builder
		for range 1 + r.Intn(most) {
			out.WriteString(from[r.Intn(len(from))])
		}
		return out.String()
	}
	f := newFixture(t, nil)
	path := filepath.Join(f.directory, "t")
	own := 0
	for range rounds {
		text := pick([]string{"a", "b", "A", "=", " ", "é", "_", "\n", "\n", "\x00", "\x00", "ab"}, 14)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		flags := []string{"-zc", "-zci", "-zcv", "-zcx", "-zcw", "-zcE", "-zcEx", "-zcF", "-zcP", "-zcPi"}[r.Intn(10)]
		pieces := []string{"a", "b", ".", "^", "$", "[^a]", "[[:space:]]", `\s`, `\W`, "a*", ".*", "é", "=", "ab"}
		if strings.Contains(flags, "P") {
			pieces = []string{"a", "b", ".", "^", "[^a]", `\n`, "a*", ".*", "=", "ab", "(a|b)"}
		} else if strings.Contains(flags, "E") {
			pieces = append(pieces, "(a|b)", "b+", "a|", "|b")
		}
		pattern := pick(pieces, 4)
		if _, err := prepareGrep("grep", []string{flags, "-e", pattern, "t"}); err != nil {
			continue
		}
		own++
		command := exec.Command(system, flags, "-e", pattern, path)
		command.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
		out, _ := command.Output()
		want, got := strings.TrimSpace(string(out)), strings.TrimSpace(strings.Split(f.run("export LC_ALL=C.UTF-8; grep "+flags+" -e "+shellQuoted(pattern)+" t"), "\n")[0])
		if got != want {
			t.Errorf("seed %d: grep %s %q over %q: nib counts %q, GNU grep %q", seed, flags, pattern, text, got, want)
		}
	}
	if own < rounds/2 {
		t.Errorf("only %d of %d patterns were nib's own to match", own, rounds)
	}
}

func shellQuoted(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }
