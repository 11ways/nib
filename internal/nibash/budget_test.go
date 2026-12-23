//go:build linux

package nibash

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

// limited is a fixture whose calls' programs share 64 MB; the test is skipped where the system gives nib no limits.
func limited(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	if err := platform.Budgets(); err != nil {
		t.Skip(err)
	}
	f := newFixture(t, files)
	f.shell.Limiting(64 << 20)
	return f
}

// hog holds 300 MB: tail keeps a text without a line break whole.
const hog = "sh -c 'head -c 300000000 /dev/zero | tail -n 1 >/dev/null'"

const overNote = `[sh was stopped, and the call with it: its programs needed more than the 64M of memory they share, so nothing after it ran; memory: "128M" gives a call more]`

// groupOf is the control group a program of a call says it is in.
var groupOf = regexp.MustCompile(`(?m)^0::.*/([^/\n]+)$`)

func TestACallOverItsMemoryEndsThere(t *testing.T) {
	f := limited(t, nil)
	expect(t, f.run(hog+"; echo after"), overNote+"\n[exit 137: sh]")
	// Handled or not: what a later command would work with is not there.
	expect(t, f.run(hog+" || echo handled"), overNote+"\n[exit 137: sh]")
	expect(t, f.run("trap 'echo bye' EXIT; "+hog+"; echo after"), "bye\n"+overNote+"\n[exit 137: sh]")
	// The next call has a budget of its own, and one that asks for more gets it.
	expect(t, f.run("sh -c 'echo fine'"), "fine")
	expect(t, f.call(server.ShellCall{Command: hog + "; echo after", Memory: "600M"}), "after")
}

// A wait for a job that is gone must not end as if the job had done its work, nor its sibling go on half of what the call was for.
func TestACallAndItsJobsEndTogether(t *testing.T) {
	f := limited(t, nil)
	expect(t, f.run("sh -c 'sleep 30' & "+hog+" & wait; echo after"), overNote+"\n[exit 137]")
	if out := f.run("jobs"); strings.Count(out, "finished, exit 137") != 2 {
		t.Errorf("the jobs after the call: %s", out)
	}
}

func TestAJobOverItsMemorySaysSoInItsLog(t *testing.T) {
	f := limited(t, nil)
	started := f.call(server.ShellCall{Command: hog + "; echo after", Background: true})
	log := regexp.MustCompile(`output: (\S+)\]`).FindStringSubmatch(started)
	if log == nil {
		t.Fatal(started)
	}
	f.run("wait %1")
	content, err := os.ReadFile(log[1])
	if err != nil || strings.TrimSpace(string(content)) != overNote {
		t.Errorf("the log holds %q, %v", content, err)
	}
}

func TestACallAndItsJobsShareOneBudget(t *testing.T) {
	f := limited(t, nil)
	group := func(command string) []string {
		var found []string
		for _, match := range groupOf.FindAllStringSubmatch(f.run(command), -1) {
			found = append(found, match[1])
		}
		return found
	}
	first := group("cp /proc/self/cgroup a; cp /proc/self/cgroup b & wait; sh -c 'cat a b'")
	if len(first) != 2 || first[0] != first[1] || !strings.HasPrefix(first[0], "call-") {
		t.Fatalf("the call and its job ran in %v", first)
	}
	if second := group("sh -c 'cat /proc/self/cgroup'"); len(second) != 1 || second[0] == first[0] {
		t.Errorf("the next call ran in %v, the first in %v", second, first)
	}
}

func TestAProgramNibJSONLeavesUnlimited(t *testing.T) {
	const facts = "sh -c 'cat /proc/self/cgroup; sleep 0.1; cat /proc/self/oom_score_adj'"
	own, err := os.ReadFile("/proc/self/oom_score_adj")
	if err != nil {
		t.Fatal(err)
	}
	f := limited(t, map[string]string{
		"nib.json":       `{"rules": [{"program": "forbidden", "why": "no"}]}`,
		"below/nib.json": `{"unlimited": ["/bin/sh"]}`,
	})
	if out := f.run(facts); !strings.Contains(out, "/call-") {
		t.Errorf("a program no nib.json names: %s", out)
	}
	if out := f.run("cd below; " + facts); !strings.Contains(out, "/nib\n") || !strings.HasSuffix(out, "\n"+strings.TrimSpace(string(own))) {
		t.Errorf("a program nib.json names: %s", out)
	}
	// A file that only names programs without a limit hides no rules above it.
	if out := f.run("cd below; forbidden"); !strings.Contains(out, "is against a rule in "+filepath.Join(f.directory, "nib.json")) {
		t.Errorf("the rules above: %s", out)
	}
}

func TestWhatACallStartsIsMarkedAsTheFirstToGo(t *testing.T) {
	f := limited(t, nil)
	f.call(server.ShellCall{Command: "sh -c 'sleep 60 & echo $$ $! > pids.new; mv pids.new pids; wait'", Background: true})
	defer f.run("kill %1; wait %1")
	deadline := time.Now().Add(10 * time.Second)
	for {
		var marks []string
		pids, _ := os.ReadFile(filepath.Join(f.directory, "pids"))
		for _, pid := range strings.Fields(string(pids)) {
			score, _ := os.ReadFile("/proc/" + pid + "/oom_score_adj")
			marks = append(marks, strings.TrimSpace(string(score)))
		}
		if slices.Equal(marks, []string{"1000", "1000"}) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a program and what it started at once are marked %v", marks)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMemoryThatCannotBeHad(t *testing.T) {
	f := limited(t, nil)
	expect(t, f.call(server.ShellCall{Command: "echo x", Memory: "lots"}), "nibash: memory is a size like 8G or 500M, not \"lots\"\n[exit 2]")
	off := newFixture(t, nil)
	expect(t, off.call(server.ShellCall{Command: "echo x", Memory: "1G"}), "[memory: \"1G\" has no effect: nib was started without memory limits]\nx")
	expect(t, off.run("echo x"), "x")
	// systemd refused: silent where the tool never promised a limit, told where it was offered with one before the refusal came.
	refused := newFixture(t, nil)
	known := make(chan struct{})
	close(known)
	refused.shell.memory, refused.shell.limits = DefaultMemory, &limiting{known: known, why: errors.New("no scope")}
	expect(t, refused.run("echo x"), "x")
	if refused.shell.Memory() != "" {
		t.Error("a limit is offered where systemd refused")
	}
	refused.shell.promised.Store(true)
	expect(t, refused.run("echo x"), "[nothing limited the memory of this call's programs: no scope]\nx")
}

// When what is above a call's budget runs out, as the whole machine does, the kernel must take the call's program and not nib.
func TestWhereTheMachineRunsOutNibashsProgramsGoFirst(t *testing.T) {
	f := limited(t, nil)
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	_, path, _ := strings.Cut(strings.TrimSpace(string(membership)), "0::")
	scope := filepath.Join("/sys/fs/cgroup", filepath.Dir(path))
	tell := func(file, value string) {
		if err := os.WriteFile(filepath.Join(scope, file), []byte(value), 0); err != nil {
			t.Fatal(err)
		}
	}
	current, err := os.ReadFile(filepath.Join(scope, "memory.current"))
	if err != nil {
		t.Fatal(err)
	}
	used, err := strconv.ParseInt(strings.TrimSpace(string(current)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tell("memory.max", "max"); tell("memory.swap.max", "max") })
	tell("memory.swap.max", "0")
	tell("memory.max", strconv.FormatInt(used+100<<20, 10))
	expect(t, f.call(server.ShellCall{Command: hog + "; echo after", Memory: "2G"}),
		"[sh was stopped, and the call with it: the whole machine ran out of memory, and what nibash runs goes first, so nothing after it ran]\n[exit 137: sh]")
}

func TestDescriptionSaysWhatACallMayHold(t *testing.T) {
	if err := platform.Budgets(); err != nil {
		t.Skip(err)
	}
	for _, kind := range decider.Kinds() {
		shell := New(engine.New(), false).Limiting(DefaultMemory).Summarizing(&fakeSummarizer{})
		if kind != decider.Fixed {
			shell.Deciding(&fakeDecider{kind: kind})
		}
		text := shell.Description()
		if len(text) > 2048 || !strings.Contains(text, "need over 2G of memory is stopped (memory gives more)") || strings.Contains(text, "%!") {
			t.Errorf("%s: %d characters:\n%s", kind, len(text), text)
		}
		if shell.Memory() != "2G" {
			t.Errorf("Memory says %q", shell.Memory())
		}
	}
	if off := New(engine.New(), false); off.Memory() != "" || strings.Contains(off.Description(), "memory") {
		t.Errorf("without limits: %q, %s", off.Memory(), off.Description())
	}
}

func TestAmount(t *testing.T) {
	for bytes, want := range map[int64]string{2 << 30: "2G", 3 << 29: "1.5G", 500 << 20: "500M", 1 << 10: "1K", 12: "12"} {
		if got := Amount(bytes); got != want {
			t.Errorf("%d is %s, not %s", bytes, want, got)
		}
	}
}
