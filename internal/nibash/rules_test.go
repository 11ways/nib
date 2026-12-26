package nibash

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/server"
)

const buildRules = `{"rules": [
  {"program": "zenit-dev", "args": "^(build|test)( |$)", "why": "builds and tests go through the zd_build / zd_test tools"},
  {"program": ["gradlew", "gradle"], "why": "Gradle runs through zenit-dev's MCP tools"}
]}`

// judge is a decision model for rules: broken picks the rules a command breaks, failure makes it answer none.
type judge struct {
	fakeDecider
	broken  func(q decider.RuleQuestion) []int
	failure string
	asked   []decider.RuleQuestion
}

func (j *judge) Breaks(_ context.Context, q decider.RuleQuestion) decider.RuleVerdict {
	j.asked = append(j.asked, q)
	if j.failure != "" {
		return decider.RuleVerdict{Failure: j.failure}
	}
	return decider.RuleVerdict{Broken: j.broken(q), Who: "typesafe/jev-1.14"}
}

func newJudge(broken func(q decider.RuleQuestion) []int) *judge {
	return &judge{fakeDecider: fakeDecider{kind: decider.OpenRouter, choose: func(decider.Input) decider.Choice { return decider.Choice{} }}, broken: broken}
}

func TestRulesRefuseTheBuildLoopOfAnotherCheckout(t *testing.T) {
	f := newFixture(t, map[string]string{"wording/nib.json": buildRules, "wording/a/x": "", "tools/zenit-dev": "#!/bin/sh\necho ran >> ran.txt\n"})
	t.Setenv("HOME", f.directory)
	os.Chmod(filepath.Join(f.directory, "tools/zenit-dev"), 0o755)
	// The call starts where no nib.json holds rules, and cds into a checkout whose rules forbid it, as the agent's loop did.
	command := `cd ~/wording && S=` + f.directory + `/scratch; : > $S/b11.txt; for d in a b; do (cd $d && ~/tools/zenit-dev build > $S/b11-$(basename $d).log 2>&1; echo "$d $?" >> $S/b11.txt); done`
	out := f.call(server.ShellCall{Command: command, Background: true})
	want := "[nothing ran: zenit-dev build is against a rule in " + filepath.Join(f.directory, "wording/nib.json") + ": builds and tests go through the zd_build / zd_test tools]\n[exit 126]"
	if out != want {
		t.Fatalf("got %q\nwant %q", out, want)
	}
	for _, path := range []string{"scratch", "wording/a/ran.txt"} {
		if _, err := os.Stat(filepath.Join(f.directory, path)); err == nil {
			t.Fatalf("%s exists: something ran", path)
		}
	}
	if jobs := f.run("jobs"); jobs != "(no output)" {
		t.Fatalf("a refused background call must start no job: %q", jobs)
	}
}

func TestRulesFindCommandsInsideShellsSubstitutionsAndWrappers(t *testing.T) {
	f := newFixture(t, map[string]string{"nib.json": buildRules})
	for _, command := range []string{
		"bash -c 'cd sub && zenit-dev test --all'",
		"sh -ec \"zenit-dev build\"",
		"echo $(zenit-dev build)",
		"timeout 60 ./gradlew test",
		"env JAVA_HOME=/opt/java nice -n 5 gradle check",
		"eval zenit-dev build",
		"ls | xargs -n1 /opt/zd/zenit-dev test",
		"env X=$Y ./gradlew", "timeout $T ./gradlew test", "bash ./gradlew", "sh -e ./gradlew x", "source ./gradlew", "find . -exec ./gradlew {} ';'",
	} {
		if out := f.run(command); !strings.HasPrefix(out, "[nothing ran: ") || !strings.HasSuffix(out, "\n[exit 126]") {
			t.Errorf("%s: %q", command, out)
		}
	}
	for _, command := range []string{"echo zenit-dev build", "zenit-dev status", "grep -r gradle .", "git commit -m 'zenit-dev build'"} {
		if out := f.run(command); strings.Contains(out, "nothing ran") {
			t.Errorf("%s must run: %q", command, out)
		}
	}
}

// TestRulesHoldForWhatOnlyRunningACommandTells runs commands whose program or arguments come from expansions: the one a rule names does not
// run, and ends the call.
func TestRulesHoldForWhatOnlyRunningACommandTells(t *testing.T) {
	f := newFixture(t, map[string]string{"nib.json": `{"rules": [{"program": "git", "args": "^push", "why": "the user pushes"}, {"program": "tool", "args": "^build", "why": "use the build tool"}]}`,
		"tool": "#!/bin/sh\necho ran $*\n", "inner/nib.json": `{"rules": [{"program": "tool", "why": "not here"}]}`, "plain/x": ""})
	_ = os.Chmod(filepath.Join(f.directory, "tool"), 0o755)
	_ = os.Chmod(filepath.Join(f.directory, "inner"), 0o755)
	rule := func(command, file, why string) string {
		return fmt.Sprintf("[%s did not run, nor what came after it: it is against a rule in %s: %s]\n[exit 126]", command, filepath.Join(f.directory, file), why)
	}
	for command, want := range map[string]string{
		"t=build; ./tool $t; echo after":                                rule("tool build", "nib.json", "use the build tool"),
		"echo before; g=./tool; $g build || echo no":                    "before\n" + rule("tool build", "nib.json", "use the build tool"),
		"for t in test build; do ./tool $t; done; echo x":               "ran test\n" + rule("tool build", "nib.json", "use the build tool"),
		"p=push; git -C . $p":                                           rule("git push", "nib.json", "the user pushes"),
		"s='./tool build'; bash -c \"$s\"":                              rule("tool build", "nib.json", "use the build tool"),
		"d=inner; cd $d; ../tool test; echo after":                      rule("tool test", "inner/nib.json", "not here"),
		"t=build; (./tool $t; echo inside); echo after":                 rule("tool build", "nib.json", "use the build tool"),
		"t=build; ./tool $t & wait; echo done | tr a-z A-Z":             "",
		"t=test; ./tool $t; git -C . --version | grep -c 'git version'": "ran test\n1",
	} {
		out := f.run(command)
		if want == "" {
			if strings.Contains(out, "ran build") || !strings.Contains(out, "tool build did not run") {
				t.Errorf("%s: %q", command, out)
			}
			continue
		}
		if out != want {
			t.Errorf("%s\ngot  %q\nwant %q", command, out, want)
		}
	}
	if out := f.run("git -C . push"); !strings.HasPrefix(out, "[nothing ran: git push is against a rule") {
		t.Errorf("git's options before the subcommand hide it: %q", out)
	}
}

func TestAllowedCommandsPrintWhatTheyDidWithoutRules(t *testing.T) {
	ruled := newFixture(t, map[string]string{"nib.json": buildRules, "a.txt": "one\ntwo\n"})
	plain := newFixture(t, map[string]string{"a.txt": "one\ntwo\n"})
	for _, command := range []string{"echo hi; printf 'x\\ny\\n'", "wc -l a.txt", "false"} {
		if got, want := ruled.run(command), plain.run(command); got != want {
			t.Errorf("%s: %q, without rules %q", command, got, want)
		}
	}
}

func TestVagueRulesAreJudgedByTheDecisionModel(t *testing.T) {
	rules := `{"rules": [{"rule": "Do not run full test suites or long builds directly.", "why": "Use the zenit-dev MCP tools."}, {"rule": "Never push to master."}]}`
	f := newFixture(t, map[string]string{"nib.json": rules})
	j := newJudge(func(q decider.RuleQuestion) []int {
		if strings.Contains(q.Command, "gradle") {
			return []int{0}
		}
		return nil
	})
	f.shell.Deciding(j)
	out := f.call(server.ShellCall{Command: "gradle test", Description: "run every test"})
	want := "[nothing ran: typesafe/jev-1.14 judged it against a rule in " + filepath.Join(f.directory, "nib.json") + ": Do not run full test suites or long builds directly. Use the zenit-dev MCP tools.]\n[exit 126]"
	if out != want {
		t.Fatalf("got %q\nwant %q", out, want)
	}
	q := j.asked[0]
	if q.Command != "gradle test" || q.Purpose != "run every test" || q.Directory != f.directory || len(q.Rules) != 2 || q.Rules[1] != "Never push to master." {
		t.Fatalf("asked %+v", q)
	}
	if out := f.run("echo fine"); out != "fine" {
		t.Fatalf("a command no rule forbids runs as it would: %q", out)
	}
}

func TestAVagueRuleWithAMatchIsAskedOnlyWhenTheCommandTextMatches(t *testing.T) {
	rules := `{"rules": [{"rule": "Do not pipe or filter zenit-dev's output.", "match": "zenit-dev"}, {"rule": "Do not run whole test suites directly.", "match": "gradle|test"}, {"rule": "Never push to master."}]}`
	f := newFixture(t, map[string]string{"nib.json": rules})
	j := newJudge(func(q decider.RuleQuestion) []int {
		if strings.Contains(q.Command, "| grep") {
			return []int{0}
		}
		return nil
	})
	f.shell.Deciding(j)
	if out := f.run("zenit-dev status | grep fail"); !strings.Contains(out, "against a rule in "+filepath.Join(f.directory, "nib.json")+": Do not pipe or filter zenit-dev's output.]") {
		t.Fatalf("got %q", out)
	}
	f.run("echo zenit-dev test")
	if len(j.asked) != 2 || !slices.Equal(j.asked[0].Rules, []string{"Do not pipe or filter zenit-dev's output.", "Never push to master."}) || len(j.asked[1].Rules) != 3 {
		t.Fatalf("asked %+v", j.asked)
	}
	// With every vague rule scoped, a command no pattern matches asks nothing.
	scoped := newFixture(t, map[string]string{"nib.json": `{"rules": [{"rule": "Do not pipe or filter zenit-dev's output.", "match": "zenit-dev"}]}`})
	quiet := newJudge(func(decider.RuleQuestion) []int { return []int{0} })
	scoped.shell.Deciding(quiet)
	if out := scoped.run("echo fine | cat"); out != "fine" || len(quiet.asked) != 0 {
		t.Fatalf("got %q, asked %+v", out, quiet.asked)
	}
}

func TestAVagueRuleNamingProgramsIsAskedOnlyOfACallThatRunsOne(t *testing.T) {
	rules := `{"rules": [{"rule": "Do not pipe or filter zenit-dev's output.", "program": "zenit-dev"}, {"rule": "Do not watch a build.", "program": "zenit-dev", "args": "^build"}]}`
	f := newFixture(t, map[string]string{"nib.json": rules, ".zenit-dev/state.db": ""})
	j := newJudge(func(q decider.RuleQuestion) []int {
		if strings.Contains(q.Command, "| grep") {
			return []int{0}
		}
		return nil
	})
	f.shell.Deciding(j)
	// A path that holds the program's name runs something else, so the model is not asked.
	if out := f.run("ls .zenit-dev | grep state"); out != "state.db" || len(j.asked) != 0 {
		t.Fatalf("got %q, asked %+v", out, j.asked)
	}
	if out := f.run("zenit-dev status | grep fail"); !strings.Contains(out, "against a rule in "+filepath.Join(f.directory, "nib.json")+": Do not pipe or filter zenit-dev's output.]") {
		t.Fatalf("got %q", out)
	}
	if len(j.asked) != 1 || !slices.Equal(j.asked[0].Rules, []string{"Do not pipe or filter zenit-dev's output."}) || !slices.Equal(j.asked[0].Programs, []string{"zenit-dev", "grep"}) {
		t.Fatalf("asked %+v", j.asked)
	}
	f.run("env X=1 zenit-dev build --watch")
	if len(j.asked) != 2 || len(j.asked[1].Rules) != 2 || !slices.Equal(j.asked[1].Programs, []string{"env", "zenit-dev"}) {
		t.Fatalf("asked %+v", j.asked)
	}
}

func TestAPipedRuleRefusesAProgramWhoseOutputGoesIntoAPipeWithoutAModel(t *testing.T) {
	rules := `{"rules": [{"rule": "Do not pipe zenit-dev's output.", "program": "zenit-dev", "piped": true, "why": "Read a saved failure."}]}`
	f := newFixture(t, map[string]string{"nib.json": rules, ".zenit-dev/state.log": "state\n", "zenit-dev": "#!/bin/sh\necho ran\n"})
	_ = os.Chmod(filepath.Join(f.directory, "zenit-dev"), 0o755)
	j := newJudge(func(decider.RuleQuestion) []int { return []int{0} })
	f.shell.Deciding(j)
	want := "[nothing ran: zenit-dev status is against a rule in " + filepath.Join(f.directory, "nib.json") + ": Do not pipe zenit-dev's output. Read a saved failure.]\n[exit 126]"
	for _, command := range []string{
		"./zenit-dev status | head",
		"./zenit-dev status 2>&1 | tail -5 | cut -c1-9",
		"echo a | ./zenit-dev status |& grep x",
		"(cd . && ./zenit-dev status) | head",
		"{ ./zenit-dev status; echo; } | head",
		"for i in 1 2; do ./zenit-dev status; done | head",
		"timeout 60 ./zenit-dev status | head",
		"bash -c './zenit-dev status' | head",
		"x=$(./zenit-dev status | head -1)",
		"grep x <(./zenit-dev status)",
		"./zenit-dev status > >(head)",
		// The errors alone go into the pipe.
		"./zenit-dev status 2>&1 >/dev/null | head",
		"{ ./zenit-dev status >/dev/null; } 2>&1 | head",
	} {
		if out := f.run(command); out != want {
			t.Errorf("%s: %q", command, out)
		}
	}
	for _, command := range []string{
		"./zenit-dev status",
		"./zenit-dev status; echo a | head",
		"cat .zenit-dev/state.log | head",
		"echo ./zenit-dev status | head",
		"./zenit-dev status > out.txt 2>&1; head out.txt",
		"{ ./zenit-dev status >/dev/null 2>&1; echo done; } | head",
		"./zenit-dev status &>/dev/null | cat",
		"echo $(./zenit-dev status) | head",
		"echo a | ./zenit-dev status",
		// Where the output goes shows only in the line as written, so a name from an expansion passes.
		"z=./zenit-dev; $z status",
	} {
		if out := f.run(command); strings.Contains(out, "against a rule") {
			t.Errorf("%s must run: %q", command, out)
		}
	}
	if len(j.asked) != 0 {
		t.Fatalf("a piped rule asks no model: %+v", j.asked)
	}
}

func TestVagueRulesUncheckedRunTheCommandAndSaySoOnce(t *testing.T) {
	rules := `{"rules": [{"rule": "Do not run long builds directly."}]}`
	f := newFixture(t, map[string]string{"nib.json": rules})
	path := filepath.Join(f.directory, "nib.json")
	if out := f.run("echo a"); out != "[the vague rules in "+path+" were not checked (no decision model is configured); the command ran]\na" {
		t.Fatalf("without a decision model: %q", out)
	}
	if out := f.run("echo b"); out != "b" {
		t.Fatalf("the note is shown once: %q", out)
	}
	failing := newFixture(t, map[string]string{"nib.json": rules})
	j := newJudge(nil)
	j.failure = "timeout after 30s"
	failing.shell.Deciding(j)
	if out := failing.run("echo c"); !strings.HasPrefix(out, "[the vague rules in ") || !strings.Contains(out, "(timeout after 30s)") || !strings.HasSuffix(out, "\nc") {
		t.Fatalf("a model failure: %q", out)
	}
}

func TestExactRulesNeedNoModelAndNoRulesAskNothing(t *testing.T) {
	f := newFixture(t, map[string]string{"nib.json": buildRules})
	j := newJudge(func(decider.RuleQuestion) []int { return []int{0} })
	f.shell.Deciding(j)
	if out := f.run("gradle build"); !strings.HasPrefix(out, "[nothing ran: gradle build is against a rule") {
		t.Fatalf("got %q", out)
	}
	bare := newFixture(t, nil)
	bare.shell.Deciding(j)
	if out := bare.run("echo x"); out != "x" {
		t.Fatalf("got %q", out)
	}
	if len(j.asked) != 0 {
		t.Fatalf("no vague rule, no question: %+v", j.asked)
	}
}

func TestARefusedCommandReadingANibLogPointsAtSkim(t *testing.T) {
	rules := `{"rules": [{"program": "awk", "why": "no awk here"}, {"rule": "Do not pipe or filter zenit-dev's output."}]}`
	f := newFixture(t, map[string]string{"nib.json": rules})
	f.shell.Deciding(newJudge(func(q decider.RuleQuestion) []int {
		if strings.Contains(q.Command, "sort") {
			return []int{0}
		}
		return nil
	}))
	first, second := f.shell.logs.save("a 1\nb 2\n"), f.shell.logs.save("c 3\n")
	if first.path == "" || second.path == "" {
		t.Fatal("no log was saved")
	}
	hint := func(paths ...string) string {
		return "\n[" + engine.Skim + " " + strings.Join(paths, ", ") + " with an expect answers this without a pipe]\n[exit 126]"
	}
	for command, want := range map[string]string{
		"awk '{print $1}' " + first.path:                          hint(first.path),
		"sort < " + first.path + " | uniq -c; cat " + second.path: hint(first.path, second.path),
	} {
		if out := f.run(command); !strings.HasPrefix(out, "[nothing ran: ") || !strings.HasSuffix(out, want) || strings.Count(out, engine.Skim+" ") != 1 {
			t.Errorf("%s: %q, want it to end %q", command, out, want)
		}
	}
	// A refusal reading no log of nib's gets no pointer.
	if out := f.run("awk '{print $1}' nib.json"); !strings.HasPrefix(out, "[nothing ran: ") || strings.Contains(out, engine.Skim+" ") {
		t.Errorf("got %q", out)
	}
}

func TestAMalformedRulesFileRefusesNamingIt(t *testing.T) {
	for _, content := range []string{`{"rules": [{"program": "gradle"}]}`, `{"rules": [{"why": "z"}]}`, `{"rules": [{"rule": "y", "args": "z"}]}`, `{"rules": [{"program": "x", "args": "(", "why": "z"}]}`, `{"rules": [{"program": "x", "match": "y", "why": "z"}]}`, `{"rules": [{"rule": "y", "match": "("}]}`, `{"rules": [{"rule": "y", "piped": true}]}`, `{"rules": [{"program": "x", "piped": true}]}`, `{"rules": [{"program": "x", "piped": true, "rule": "y", "match": "z"}]}`, `{"rules": `} {
		f := newFixture(t, map[string]string{"nib.json": content})
		out := f.run("echo x")
		if !strings.HasPrefix(out, "[nothing ran: the rules in "+filepath.Join(f.directory, "nib.json")+" cannot be read: ") || !strings.HasSuffix(out, "\n[exit 126]") {
			t.Errorf("%s: %q", content, out)
		}
	}
}

func TestRulesHoldInTheSandbox(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}
	f := newFixture(t, map[string]string{"nib.json": buildRules})
	f.sandbox = true
	if out := f.run("gradle build"); !strings.HasPrefix(out, "[nothing ran: gradle build is against a rule") {
		t.Fatalf("got %q", out)
	}
	if out := f.run("echo x"); out != "x" {
		t.Fatalf("got %q", out)
	}
}
