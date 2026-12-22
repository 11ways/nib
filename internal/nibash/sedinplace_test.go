package nibash

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// sedScripts makes random sed scripts of the kinds nib runs itself.
type sedScripts struct{ *rand.Rand }

func (r sedScripts) of(choices ...string) string { return choices[r.Intn(len(choices))] }

func (r sedScripts) pattern(extended bool) string {
	atom := func() string {
		return r.of("a", "b", "é", " ", "ab", ".", "[ab]", "[^a]", "[^\"é]", "[a-c]", "[A-Z]", "[a-z]", "[^a-z]", `\.`, `"`, "1", "[[:alpha:]]", "[[:space:]]", `\w`, `\s`, "x", "[0-9]", "[A-Fa-f]", "[^A-Z]")
	}
	var b strings.Builder
	if r.Intn(6) == 0 {
		b.WriteString(r.of("^", `\b`))
	}
	for range 1 + r.Intn(3) {
		piece := atom()
		if r.Intn(4) == 0 {
			if piece = "(" + atom() + r.of("", atom()) + ")"; !extended {
				piece = `\(` + strings.TrimSuffix(strings.TrimPrefix(piece, "("), ")") + `\)`
			}
		}
		b.WriteString(piece)
		if r.Intn(3) == 0 {
			repeat := r.of("*", "+", "?", "{2}", "{1,2}")
			if !extended {
				repeat = strings.NewReplacer("+", `\+`, "?", `\?`, "{", `\{`, "}", `\}`).Replace(repeat)
			}
			b.WriteString(repeat)
		}
	}
	if r.Intn(8) == 0 {
		b.WriteString("$")
	}
	return b.String()
}

func (r sedScripts) address(extended bool) string {
	return r.of("1", "2", "3", "$", "0~2", "2~3", "/"+r.pattern(extended)+"/", "/"+r.pattern(extended)+"/I", "4")
}

func (r sedScripts) command(extended bool, depth int) string {
	prefix := ""
	if r.Intn(2) == 0 {
		if prefix = r.address(extended); r.Intn(3) == 0 {
			prefix += "," + r.of("3", "$", "+1", "1", "/"+r.pattern(extended)+"/")
		}
		if r.Intn(5) == 0 {
			prefix += "!"
		}
	}
	switch r.Intn(12) {
	case 0:
		return prefix + "d"
	case 1:
		return prefix + "p"
	case 2:
		return prefix + "="
	case 3:
		return prefix + r.of("a", "i", "c") + r.of("added", " two words", `\`+"\nline é") + "\n"
	case 4:
		return prefix + "y/abé/bca/"
	case 5:
		if strings.Contains(prefix, ",") {
			return "2q"
		}
		return prefix + r.of("q", "Q", "q3")
	case 6:
		if depth == 0 {
			return prefix + "{" + r.command(extended, 1) + ";" + r.command(extended, 1) + "}"
		}
	}
	replacement := r.of("X", "", "&&", "[&]", `\n`, `é`, `\U&`, `\u&x`, `\t`, `a\&b`, `\L&\E-`)
	return prefix + "s/" + r.pattern(extended) + "/" + replacement + "/" + r.of("", "g", "2", "p", "I", "gI", "2g")
}

func (r sedScripts) text() string {
	var b strings.Builder
	for range r.Intn(7) {
		for range r.Intn(6) {
			b.WriteString(r.of("a", "b", "c", "ab", "é", " ", "x", ".", "\"", "1", "É", "B", "Z", "-", "$", "aab", "\t"))
		}
		b.WriteString(r.of("\n", "\n", "\n", "\r\n"))
	}
	return b.String() + r.of("", "", "a", "é b", "ab1")
}

// TestSedEditsFilesAsTheSystemSedDoes runs random scripts over random texts through nib's sed -i and the system's and compares the files to the
// byte. NIB_SED_ROUNDS runs more of them.
func TestSedEditsFilesAsTheSystemSedDoes(t *testing.T) {
	system, err := exec.LookPath("sed")
	if err != nil || runtime.GOOS != "linux" {
		t.Skip("GNU sed is not installed")
	}
	rounds, seed := 400, int64(1)
	if given, err := strconv.Atoi(os.Getenv("NIB_SED_ROUNDS")); err == nil {
		rounds, seed = given, rand.Int63()
	}
	// The machine's own locale, where that is one of UTF-8.
	environment := os.Environ()
	if !strings.Contains(strings.ToLower(os.Getenv("LC_ALL")+os.Getenv("LANG")), "utf") {
		environment = append(environment, "LC_ALL=C.UTF-8")
	}
	r := sedScripts{rand.New(rand.NewSource(seed))}
	directory, own := t.TempDir(), 0
	for round := 0; round < rounds; round++ {
		extended := r.Intn(2) == 0
		parts := make([]string, 1+r.Intn(3))
		for i := range parts {
			parts[i] = r.command(extended, 0)
		}
		script := strings.Join(parts, "\n")
		args := []string{"-e", script}
		if extended {
			args = append([]string{"-E"}, args...)
		}
		if r.Intn(5) == 0 {
			args = append([]string{"-n"}, args...)
		}
		prepared, err := prepareSed("sed", args)
		if err != nil {
			if !errors.Is(err, errUnsupported) {
				t.Fatalf("%q: %v", args, err)
			}
			continue
		}
		p, text := prepared.(*sedPlan), r.text()
		if !p.exactOn(text, true) {
			continue
		}
		own++
		got, _, status := p.onText(text)
		file := filepath.Join(directory, "f")
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(system, append(append([]string{"-i"}, args...), file)...)
		cmd.Env = environment
		out, err := cmd.CombinedOutput()
		if exitOf(err) != status || len(out) > 0 {
			t.Errorf("sed -i %q on %q: status %d, %s, nib %d", args, text, exitOf(err), out, status)
			continue
		}
		if want, _ := os.ReadFile(file); string(want) != got {
			t.Errorf("sed -i %q on %q (seed %d)\ngot  %q\nwant %q", args, text, seed, got, want)
		}
	}
	if own < rounds/4 {
		t.Errorf("only %d of %d scripts were nib's own", own, rounds)
	}
}

func exitOf(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}

// TestSedInPlaceShowsWhatItChanged checks what the agent is told of an edit it asked sed for, of a file it never read too, and where the
// system sed takes over.
func TestSedInPlaceShowsWhatItChanged(t *testing.T) {
	files := map[string]string{"a.txt": "one\ntwo\nthree\n", "b.txt": "two\n", "c.txt": "two\n", "bin": "two\x00\n", "é.txt": "é two\n"}
	for i := range 14 {
		files[fmt.Sprintf("many/f%02d", i)] = "x\ny\n"
	}
	f := newFixture(t, files)
	out := f.run("sed -i 's/two/2/' a.txt")
	expect(t, out, fmt.Sprintf("[changed by this command: a.txt#%s (was #%s, +1 -1)]\n[a.txt#%[1]s]\n-|two\n+2:2", tagOf(t, out), wasTag(t, out)))
	// The rows are the agent's to edit from.
	if _, err := f.engine.Patch(f.tools(), fmt.Sprintf("[a.txt#%s]\nPUT 2:\n+TWO", tagOf(t, out))); err != nil {
		t.Errorf("an edit from the row sed's change printed: %v", err)
	}
	// Files past the first ten the agent never saw are counted.
	out = f.run("sed -i s/x/z/ many/*")
	if strings.Count(out, "many/f") < 10 || strings.Contains(out, "many/f13") || !strings.Contains(out, ", 4 files more (+4 -4 in all)]") {
		t.Errorf("many files: %s", out)
	}
	// From the binary file on the system sed edits, and the files after it all the same.
	out = f.run("sed -i s/two/2/ b.txt bin c.txt; cat b.txt c.txt")
	if !strings.HasSuffix(strings.Split(out, "\n[changed")[0], "]\n1:2") || !strings.Contains(out, "b.txt#") || !strings.Contains(out, "c.txt#") {
		t.Errorf("a file nib leaves to the system sed among others: %s", out)
	}
	if data, _ := os.ReadFile(filepath.Join(f.directory, "bin")); string(data) != "2\x00\n" {
		t.Errorf("the binary file: %q", data)
	}
	// \w on letters past ASCII is the C library's to say; the call lists the file all the same.
	if out = f.run(`sed -i 's/\w/X/g' é.txt`); !strings.Contains(out, "+1:X XXX") {
		t.Errorf("a pattern of letters: %s", out)
	}
	// A pipeline, a job and a function edit as well.
	f.run("f() { sed -i s/z/q/ many/f00; }; f; echo x | sed -i s/z/r/ many/f02 | cat; (sed -i s/y/Y/ many/f01) & wait")
	for name, want := range map[string]string{"f00": "q\ny\n", "f01": "z\nY\n", "f02": "r\ny\n"} {
		if data, _ := os.ReadFile(filepath.Join(f.directory, "many", name)); string(data) != want {
			t.Errorf("many/%s holds %q", name, data)
		}
	}
}

// TestSedLeavesTextTheLocaleDecidesOnToTheSystemSed checks which edits nib makes itself on text past ASCII.
func TestSedLeavesTextTheLocaleDecidesOnToTheSystemSed(t *testing.T) {
	for script, own := range map[string]bool{"s/é/e/": true, "s/x.*y/z/": true, "s/[0-9]/n/": true, "/a/d": true, "s/[a-z]/X/": false, `s/\w/X/`: false,
		`s/\bx/y/`: false, "s/x/y/I": false, "s/x*/-/g": false, `s/x/\U&/`: false, "/[[:upper:]]/d": false} {
		prepared, err := prepareSed("sed", []string{script})
		if err != nil {
			t.Fatal(err)
		}
		p := prepared.(*sedPlan)
		if p.exactOn("é x\n", true) != own || p.exactOn("é x\n", false) || strings.Contains(script, "é") == p.exactOn("e x\n", false) {
			t.Errorf("%s: on accented text %v, want %v; without characters %v; on ASCII %v", script, !own, own, p.exactOn("é x\n", false), p.exactOn("e x\n", false))
		}
	}
}

// wasTag is the tag a file had before the change out lists.
func wasTag(t *testing.T, out string) string {
	t.Helper()
	_, after, found := strings.Cut(out, "(was #")
	if !found {
		t.Fatalf("no earlier tag in %s", out)
	}
	return after[:4]
}

func TestSedInPlaceStaysInTheSandbox(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\n"})
	f.sandbox = true
	outside := filepath.Join(t.TempDir(), "o.txt")
	if err := os.WriteFile(outside, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := f.run("sed -i s/one/1/ a.txt " + outside); !strings.Contains(out, "outside the sandbox") || !strings.Contains(out, "a.txt#") || !strings.Contains(out, "[exit 4]") {
		t.Errorf("got %s", out)
	}
	if data, _ := os.ReadFile(outside); string(data) != "one\n" {
		t.Errorf("a file outside the sandbox was edited: %q", data)
	}
}
