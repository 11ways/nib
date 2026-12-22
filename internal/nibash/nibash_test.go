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
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/server"
	"github.com/11ways/nib/internal/snapshots"
)

// fixture is a shell session in a temporary directory, with the engine its commands share.
type fixture struct {
	t         *testing.T
	directory string
	engine    *engine.Engine
	shell     *Shell
	tools     func() *engine.Context
	sandbox   bool
	// names, when set, are the named directories each call's tools carry.
	names *names.View
	// markers lets rows the session already holds print as held markers.
	markers bool
}

func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		path := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := engine.New()
	f := &fixture{t: t, directory: directory, engine: e}
	f.tools = func() *engine.Context {
		tools := &engine.Context{Ctx: context.Background(), Directory: directory, Session: "s", Sandbox: f.sandbox, Markers: f.markers}
		if f.names != nil {
			tools.Names = f.names
		}
		return tools
	}
	f.shell = New(e, false)
	t.Cleanup(func() { f.shell.Close("session") })
	return f
}

// run runs one call and returns its text.
func (f *fixture) run(command string) string {
	f.t.Helper()
	return f.call(server.ShellCall{Command: command})
}

func (f *fixture) call(request server.ShellCall) string {
	f.t.Helper()
	result, err := f.shell.Run(context.Background(), "session", request, f.tools())
	if err != nil {
		f.t.Fatalf("%q: %v", request.Command, err)
	}
	return result.Text
}

func expect(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func tagOf(t *testing.T, text string) string {
	t.Helper()
	at := strings.Index(text, "#")
	if at < 0 || at+5 > len(text) {
		t.Fatalf("no tag in %q", text)
	}
	return text[at+1 : at+5]
}

const numbers = "one\ntwo needle\nthree\nfour needle\nfive\n"

func TestFileViewsPrintAnchoredRowsThatEditAccepts(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers})
	out := f.run("grep -n needle a.txt")
	tag := tagOf(t, out)
	expect(t, out, fmt.Sprintf("[a.txt#%s]\n*2:two needle\n*4:four needle", tag))
	// The rows were shown whole, so an edit anchored on them needs no read first.
	result, err := f.engine.Patch(f.tools(), fmt.Sprintf("[a.txt#%s]\nPUT 4:\n+four NEEDLE", tag))
	if err != nil {
		t.Fatalf("edit from grep rows: %v", err)
	}
	if !strings.Contains(result.Text, "[line 4 as you sent it]") {
		t.Fatalf("edit response: %s", result.Text)
	}
	// A line the shell never showed still needs a read.
	if _, err := f.engine.Patch(f.tools(), fmt.Sprintf("[a.txt#%s]\nPUT 1:\n+ONE", tagOf(t, result.Text))); err == nil || !strings.Contains(err.Error(), "never displayed") {
		t.Fatalf("an unseen line must be refused, got %v", err)
	}
}

func TestPipelinesOfNibCommandsKeepOriginAndReportFacts(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers, "sub/b.txt": "needle b\n"})
	out := f.run("cat a.txt | head -2")
	expect(t, out, fmt.Sprintf("[a.txt#%s]\n1:one\n2:two needle\n[a.txt: lines 1-2 of 5]", tagOf(t, out)))
	out = f.run("grep -rn needle . | head -1")
	if !strings.Contains(out, "*2:two needle") || !strings.HasSuffix(out, "[head: 1 of 3 matching lines shown, from 1 of 2 files]") {
		t.Fatalf("got %s", out)
	}
	expect(t, f.run("sed -n '2,3p' a.txt | wc -l"), "2")
	out = f.run("tail -n 2 a.txt")
	expect(t, out, fmt.Sprintf("[a.txt#%s]\n4:four needle\n5:five\n[a.txt: lines 4-5 of 5]", tagOf(t, out)))
}

func TestHeadAfterGrepCountsWhatGrepRowsStandFor(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers, "sub/b.txt": "needle b\n"})
	for command, fact := range map[string]string{
		// One input, a pipe included, says nothing of files.
		`printf 'x1\nx2\nx3\n' | grep x | head -1`:    "[head: 1 of 3 matching lines shown]",
		"cat a.txt sub/b.txt | grep needle | head -1": "[head: 1 of 3 matching lines shown]",
		"grep -rl needle . | head -1":                 "[head: 1 of 2 files shown]",
		"grep -rc needle . | head -1":                 "[head: 1 of 2 files shown]",
		"grep -o needle a.txt | head -1":              "[head: 1 of 2 matches shown]",
		// Context rows are not matches.
		"grep -C1 needle a.txt | head -3": "[head: 1 of 2 matching lines shown]",
	} {
		if out := f.run(command); !strings.HasSuffix(out, fact) {
			t.Errorf("%s: want %s, got %s", command, fact, out)
		}
	}
}

func TestPlainOutputShapedLikeRowsIsSetApartFromAFilesRows(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers})
	// tr makes grep's output a real program's: lines shaped like anchors, which must not read as more of a.txt's rows.
	out := f.run("sed -n 4,5p a.txt; grep -n needle a.txt | tr -d '\\r'")
	expect(t, out, fmt.Sprintf("[a.txt#%s]\n4:four needle\n5:five\n[plain program output follows, not anchors]\n2:two needle\n4:four needle\n%s", tagOf(t, out), pipedText(pipe{"grep", "tr"})))
	// Plain output not shaped like rows needs nothing between.
	out = f.run("sed -n 5p a.txt; echo done")
	expect(t, out, fmt.Sprintf("[a.txt#%s]\n5:five\ndone", tagOf(t, out)))
}

func TestAViewTheStoreDroppedStillAnchors(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "alpha\n", "b.txt": "beta\n"})
	// A store that holds one file: showing two drops the first one's view, which is still the version its tag names.
	f.engine.Store = snapshots.NewStoreWith(snapshots.Limits{Paths: 1, Versions: 1, Units: 1 << 30})
	out := f.run("cat a.txt b.txt")
	if strings.Contains(out, "changed since") || !strings.Contains(out, "\n1:alpha\n") || !strings.Contains(out, "\n1:beta") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestGrepFollowsGnuFormsBetweenNibCommands(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers, "b.txt": "needle\n"})
	// The text grep passes on carries its prefixes, so a filter after it sees what GNU grep would print.
	expect(t, f.run("grep -n needle a.txt b.txt | grep -c 'b.txt:1:'"), "1")
	expect(t, f.run("grep -c needle a.txt b.txt"), "a.txt:2\nb.txt:1")
	expect(t, f.run("grep -l needle a.txt b.txt"), "a.txt\nb.txt")
	expect(t, f.run("grep -o 'n[a-z]*le' a.txt"), "needle\nneedle")
	expect(t, f.run("grep -q needle a.txt && echo found"), "found")
	expect(t, f.run(`grep 'two\|four' a.txt | wc -l`), "2")
	expect(t, f.run("grep -E 'two|four' a.txt | wc -l"), "2")
	expect(t, f.run("grep -F 'e(' a.txt"), "[exit 1]")
}

func TestRgListsAndCountsFromItsOwnEvents(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg is not installed")
	}
	f := newFixture(t, map[string]string{"a.txt": numbers, "sub/b.txt": "needle b\n", "c.txt": "none\n"})
	// Paths and counts are no rows, so a real program after them loses no line numbers.
	expect(t, f.run("grep -l needle a.txt | sort"), "a.txt")
	// Given -l or -c, ripgrep prints plain paths or counts, not the JSON events nib reads them from.
	expect(t, f.run("rg -l needle a.txt sub/b.txt c.txt | sort"), "a.txt\nsub/b.txt")
	expect(t, f.run("rg -l needle sub | head -5"), "sub/b.txt")
	expect(t, f.run("rg -c needle a.txt"), "2")
	expect(t, f.run("rg -c needle a.txt sub/b.txt | sort"), "a.txt:2\nsub/b.txt:1")
	expect(t, f.run("rg -l needle c.txt; echo $?"), "1")
}

func TestStandardErrorMergedIntoAPipeReachesTheNextNibCommand(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers})
	// A link carries records, not bytes, so a stage whose standard error goes into the pipe writes its rows in band instead. Its failure, which
	// the pipeline's status does not tell, closes the call.
	expect(t, f.run("grep x missing.txt 2>&1 | head -3"), "grep: missing.txt: No such file or directory\n[nibash: grep exited 2 before | head -3]")
	expect(t, f.run("cat missing.txt |& wc -l"), "1\n[nibash: cat exited 1 before | wc -l]")
	out := f.run("cat a.txt missing.txt 2>&1 | head -3")
	expect(t, out, fmt.Sprintf("[a.txt#%s]\n1:one\n2:two needle\n3:three\n[nibash: cat exited 1 before | head -3]", tagOf(t, out)))
	out = f.run("cat missing.txt a.txt 2>&1 | head -2")
	expect(t, out, fmt.Sprintf("cat: missing.txt: No such file or directory\n[a.txt#%s]\n1:one\n[nibash: cat exited 1 before | head -2]", tagOf(t, out)))
	if _, err := exec.LookPath("rg"); err == nil {
		out = f.run("rg needle missing 2>&1 | head -3")
		if !strings.HasPrefix(out, "rg: missing: ") || !strings.Contains(out, "No such file or directory") {
			t.Fatalf("got:\n%s", out)
		}
	}
}

func TestANibCommandsBufferedOutputKeepsItsOrderWithItsStandardError(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\ntwo\n", "b.txt": "three\n"})
	// Into a real program, the rows wait in a buffer and the error does not: it still lands between the files, as cat wrote them.
	expect(t, f.run("cat a.txt missing.txt b.txt 2>&1 | /usr/bin/cat"), "one\ntwo\ncat: missing.txt: No such file or directory\nthree\n"+
		"[cat's rows lost their line numbers in cat; read path:A-B,C-D keeps them]\n[nibash: cat a.txt missing.txt b.txt exited 1 before | /usr/bin/cat]")
	// Into a file, the rows are there for the next command of the call.
	out := f.run("grep -n o a.txt > out.txt; /usr/bin/cat out.txt")
	if !strings.HasPrefix(out, "1:one\n2:two\n") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestRecurringBlockMarkersAreExplainedOnce(t *testing.T) {
	f := newFixture(t, nil)
	command := `for i in 1 2 3 4 5 6; do echo "step $i"; done; for r in 1 2 3; do printf 'ERROR connection closed by peer\n  at take (queue.go:42)\n  at run (worker.go:17)\nretry %s\n' $r; done; for i in 7 8 9 10 11 12; do echo "step $i"; done`
	first := f.run(command)
	if !strings.Contains(first, "[#1, 3 lines] ERROR connection closed by peer") || !strings.Contains(first, "[#1 again, 3 lines] ERROR connection closed by peer") || !strings.HasSuffix(first, "\n[a row starting [#N, K lines] begins a K-line block that recurs below; each [#N again, K lines] row stands for that block printed again there]") {
		t.Fatalf("got:\n%s", first)
	}
	if again := f.run(command); strings.Contains(again, "a row starting [#N") {
		t.Fatalf("explained twice:\n%s", again)
	}
}

func TestProgramOutputCollapsesARunOnlyWhereItsMarkerIsShorter(t *testing.T) {
	f := newFixture(t, nil)
	got := f.run(`seq 1 21; for i in 1 2 3; do echo ok; done; for i in 1 2 3; do echo "waiting for the build to finish"; done`)
	if !strings.HasSuffix(got, "\n21\nok\nok\nok\nwaiting for the build to finish\n[the line above repeats 2 more times]") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestStatusListsCallsInFlightAndJobsWithTheirOutput(t *testing.T) {
	f := newFixture(t, nil)
	owns := func(key any) (string, bool) { return "main", key == "session" }
	if status := f.shell.Status(owns, 5); len(status.Commands) != 0 || len(status.Jobs) != 0 {
		t.Fatalf("idle: %+v", status)
	}
	f.call(server.ShellCall{Command: "echo one; echo two; sleep 30", Background: true})
	done := make(chan string)
	go func() {
		done <- f.call(server.ShellCall{Command: "echo started; sleep 1", Description: "wait a second"})
	}()
	var status server.ShellStatus
	for range 100 {
		status = f.shell.Status(owns, 5)
		if len(status.Commands) == 1 && len(status.Commands[0].Tail) == 1 && len(status.Jobs) == 1 && len(status.Jobs[0].Tail) == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	command, job := status.Commands[0], status.Jobs[0]
	if command.Agent != "main" || command.Command != "echo started; sleep 1" || command.Description != "wait a second" || command.Tail[0] != "started" {
		t.Fatalf("command: %+v", command)
	}
	if job.ID != 1 || !job.Running || job.Exit != nil || strings.Join(job.Tail, ",") != "one,two" || job.Log == "" {
		t.Fatalf("job: %+v", job)
	}
	if other := f.shell.Status(func(any) (string, bool) { return "", false }, 0); len(other.Commands)+len(other.Jobs) != 0 {
		t.Fatalf("another client's status: %+v", other)
	}
	<-done
	f.run("kill %1; wait %1")
	status = f.shell.Status(owns, 0)
	if len(status.Commands) != 0 || len(status.Jobs) != 1 || status.Jobs[0].Running || status.Jobs[0].Exit == nil || status.Jobs[0].Ended == 0 || status.Jobs[0].Tail != nil {
		t.Fatalf("after: %+v", status)
	}
}

// A running command's one line of megabytes, as rg prints from a minified bundle, made nibash_status's reply too large for its client.
func TestStatusBoundsATailOfOneHugeLine(t *testing.T) {
	f := newFixture(t, nil)
	owns := func(key any) (string, bool) { return "main", key == "session" }
	done := make(chan string)
	go func() {
		done <- f.call(server.ShellCall{Command: "head -c 3000000 /dev/zero | tr '\\0' a; echo; echo last; sleep 1"})
	}()
	var status server.ShellStatus
	for range 200 {
		status = f.shell.Status(owns, MaxTail)
		if len(status.Commands) == 1 && slices.Contains(status.Commands[0].Tail, "last") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	<-done
	tail := status.Commands[0].Tail
	size := 0
	for _, line := range tail {
		size += len(line)
	}
	if !slices.Contains(tail, "last") || size > statusColumns+64 || !strings.HasSuffix(tail[0], " bytes]") {
		t.Fatalf("tail of %d bytes: %.200q", size, tail)
	}
}

func TestOtherFormsRunTheSystemProgram(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers})
	// Into a real program, into a file, inside $(...), with an option nibash lacks, or by path: plain bytes, as bash gives.
	expect(t, f.run("cat a.txt | tr a-z A-Z | head -1"), "ONE\n"+pipedText(pipe{"cat", "tr"}))
	expect(t, f.run("echo $(head -1 a.txt)"), "one")
	// A command that would be nib's own but for an option or pattern says why its output is plain, once and only when it printed.
	system := "[head ran as the system program: nib's own does not implement this form of it, so its lines are plain output, not edit anchors]"
	expect(t, f.run("head -z -n 1 a.txt; head -z -n 1 a.txt"), strings.Repeat(strings.TrimSuffix(numbers, "\n")+"\n", 2)+system)
	expect(t, f.run("grep '\\`one' a.txt"), "one\n[grep ran as the system program: its pattern needs a feature nib's own cannot run exactly, so its lines are plain output, not edit anchors]")
	expect(t, f.run("head -c 0 a.txt"), "(no output)")
	expect(t, f.run("/usr/bin/head -1 a.txt"), "one")
	// An option only an expansion supplies runs the system program, joined to other nib commands too.
	expect(t, f.run("F=-z; head $F -n 1 a.txt"), numbers+system)
	expect(t, f.run("F=-q; head $F -n 1 a.txt | wc -l"), "1")
	expect(t, f.run("F=-z; cat a.txt | head $F -n 1 | grep -c ."), "5")
	out := f.run("head -1 a.txt > first.txt; cat first.txt")
	if !strings.Contains(out, "1:one") || !strings.Contains(out, "first.txt#") {
		t.Fatalf("got %s", out)
	}
}

func TestASystemProgramReadingOnlyStandardInputGetsNoNote(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers})
	// Its lines would have been plain from nib's own too, so the note would say nothing.
	expect(t, f.run("printf 'one\\ntwo\\n' | head -q -n 1"), "one")
	expect(t, f.run("printf 'one\\n' | grep -P '\\bone'"), "one")
	expect(t, f.run("printf 'one\\n' | wc -m"), "4")
	expect(t, f.run("wc -m a.txt"), fmt.Sprintf("%d a.txt", len(numbers)))
	// A file operand's rows lost their numbers, which the note says.
	if out := f.run("grep -P '\\bone' a.txt"); !strings.HasSuffix(out, "so its lines are plain output, not edit anchors]") {
		t.Fatalf("got %s", out)
	}
}

func TestEveryCallStartsFreshExitStatusAndChangedFiles(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers})
	expect(t, f.run("cd /tmp && export FOO=bar"), "(no output)")
	expect(t, f.run("pwd; echo ${FOO-unset}"), f.directory+"\nunset")
	expect(t, f.run("false"), "[exit 1]")
	f.run("cat a.txt")
	out := f.run("echo six >> a.txt")
	if !strings.HasPrefix(out, "[changed by this command: a.txt#") || !strings.Contains(out, "(was #") {
		t.Fatalf("got %s", out)
	}
	out = f.run("cat > typed.txt <<'EOF'\nfirst\nsecond\nEOF")
	tag := tagOf(t, out)
	expect(t, out, fmt.Sprintf("[changed by this command: typed.txt#%s (new)]", tag))
	// A file the model typed whole is known, so a checked edit needs no read.
	if _, err := f.engine.Patch(f.tools(), fmt.Sprintf("[typed.txt#%s]\nPUT 2:\n~second\n+SECOND", tag)); err != nil {
		t.Fatalf("edit of typed file: %v", err)
	}
}

func TestAProgramInADeletedDirectoryIsRefusedWithTheReason(t *testing.T) {
	f := newFixture(t, nil)
	out := f.run("mkdir gone && cd gone && rmdir ../gone && mkdir -p " + f.directory + "/made; cd .. 2>/dev/null; echo still")
	if !strings.Contains(out, "nibash: mkdir: not run, since the working directory "+filepath.Join(f.directory, "gone")+" no longer exists; cd to one that does") || !strings.HasSuffix(out, "still") {
		t.Fatalf("got %s", out)
	}
	// The next call starts in the project directory again.
	expect(t, f.run("mkdir -p made && echo ok"), "ok")
}

func TestOutputIsShapedAndCutWithALog(t *testing.T) {
	f := newFixture(t, nil)
	expect(t, f.run(`printf '\033[31mred\033[0m\nx\rdone\n'`), "red\ndone")
	out := f.run("seq 1 5000")
	lines := strings.Split(out, "\n")
	if len(lines) != 301 || lines[0] != "1" || lines[len(lines)-1] != "5000" {
		t.Fatalf("got %d lines: %q ... %q", len(lines), lines[0], lines[len(lines)-1])
	}
	note := lines[100]
	if !strings.HasPrefix(note, "[nibash: 300 rows shown of 5,000 log lines; log lines 101-4800 left out; whole output: ") {
		t.Fatalf("note %q", note)
	}
	log := strings.TrimSuffix(strings.TrimPrefix(note[strings.Index(note, "whole output: "):], "whole output: "), "]")
	data, err := os.ReadFile(log)
	if err != nil || strings.Count(string(data), "\n") != 5000 {
		t.Fatalf("log %s: %v", log, err)
	}
	out = f.run("seq 1 5000 | tail -2")
	if !strings.HasPrefix(out, "4999\n5000\n[4,998 earlier lines in ") {
		t.Fatalf("got %s", out)
	}
}

func TestATailLeavingOutFewLinesSaysNothingOfThem(t *testing.T) {
	f := newFixture(t, nil)
	expect(t, f.run("seq 1 12 | tail -10"), "3\n4\n5\n6\n7\n8\n9\n10\n11\n12")
	if out := f.run("seq 1 100 | tail -10"); !strings.HasPrefix(out, "91\n") || !strings.Contains(out, "\n[90 earlier lines in ") {
		t.Fatalf("got %s", out)
	}
}

func TestJobsRunDetachedAndReportWhenDone(t *testing.T) {
	f := newFixture(t, nil)
	out := f.run("sleep 0.2 &\necho $!")
	expect(t, out, "%1\n"+f.runsOn(1))
	expect(t, f.run("wait %1; echo waited $?"), "waited 0")
	// The wait told the job's end, so the next call does not report it again.
	expect(t, f.run("echo next"), "next")
	out = f.run("sleep 30 &\nkill $!; wait $!; echo $?")
	expect(t, out, "143")
	out = f.call(server.ShellCall{Command: "echo detached", Background: true})
	if !strings.HasPrefix(out, "[job %3 started; output: ") {
		t.Fatalf("got %s", out)
	}
	time.Sleep(200 * time.Millisecond)
	f.run("true")
}

func TestATimedOutCommandGoesOnAsAJob(t *testing.T) {
	f := newFixture(t, nil)
	limit := 300
	start := time.Now()
	out := f.call(server.ShellCall{Command: "echo before; sleep 0.8; echo after", Timeout: &limit})
	if time.Since(start) > 2*time.Second || !strings.HasPrefix(out, "before\n[nibash: still running after 300ms; it goes on as job %1, output: ") {
		t.Fatalf("took %s: %s", time.Since(start), out)
	}
	log := strings.TrimSuffix(strings.SplitN(strings.SplitN(out, "output: ", 2)[1], ";", 2)[0], "]")
	expect(t, f.run("wait %1; echo $?"), "0")
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, string(data), "before\nafter\n")
	// The wait told the end, so the next call does not report it again.
	expect(t, f.run("true"), "(no output)")
}

func TestCallsRunInParallelAndCancellingStopsAWaitingCall(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan string)
	go func() {
		result, _ := f.shell.Run(ctx, "session", server.ShellCall{Command: "sleep 30.125"}, f.tools())
		stopped <- result.Text
	}()
	alive := func(pattern string) bool { return exec.Command("pgrep", "-f", pattern).Run() == nil }
	for deadline := time.Now().Add(2 * time.Second); !alive("^sleep 30.125$"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first call never started its program")
		}
	}
	start := time.Now()
	expect(t, f.run("echo beside"), "beside")
	if time.Since(start) > time.Second {
		t.Fatalf("a call waited %s behind another", time.Since(start))
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling did not end the call")
	}
	if alive("^sleep 30.125$") {
		t.Fatal("a cancelled call's program is still running")
	}
}

func TestClosingEndsJobsAndCallsThatWentOnAsJobs(t *testing.T) {
	f := newFixture(t, nil)
	limit := 200
	f.call(server.ShellCall{Command: "sleep 30.123 & sleep 30.124", Timeout: &limit})
	alive := func(pattern string) bool { return exec.Command("pgrep", "-f", pattern).Run() == nil }
	if !alive("^sleep 30.123$") || !alive("^sleep 30.124$") {
		t.Fatal("neither the job nor the timed-out program may be stopped")
	}
	f.shell.Close("session")
	time.Sleep(200 * time.Millisecond)
	if alive("^sleep 30.123$") || alive("^sleep 30.124$") {
		t.Fatal("closing the session must end its jobs")
	}
}

func TestAFailedDirectoryChangeTheCommandLeavesUnhandledEndsTheCall(t *testing.T) {
	f := newFixture(t, map[string]string{"sub/a.txt": "a\n"})
	const missing = `cd: no such file or directory: "missing"`
	const stop = "[cd missing failed, so nothing after it ran]\n[exit 1]"
	// Under bash the rest would run in the directory before, where a command meant for another one does its harm.
	for _, command := range []string{
		"cd missing; echo ran",
		"echo before; cd missing; echo ran",
		"for d in sub missing; do cd $d; done; echo ran",
		"(cd missing; echo ran); echo ran",
		"f() { cd missing; echo ran; }; f; echo ran",
		"echo $(cd missing; pwd); echo ran",
		"true && cd missing; echo ran",
		"builtin cd missing; echo ran",
		"pushd missing; echo ran",
	} {
		out := f.run(command)
		if strings.HasPrefix(out, "ran") || strings.Contains(out, "\nran") || !strings.HasSuffix(out, "failed, so nothing after it ran]\n[exit 1]") {
			t.Errorf("%s:\n%s", command, out)
		}
	}
	expect(t, f.run("echo before; cd missing; echo ran"), "before\n"+missing+"\n"+stop)
	// A failure the command line handles runs on, as under bash.
	for command, want := range map[string]string{
		"cd missing || echo handled; echo ran":           missing + "\nhandled\nran",
		"cd missing && echo no; echo ran":                missing + "\nran",
		"if cd missing; then echo no; fi; echo ran":      missing + "\nran",
		"! cd missing; echo ran":                         missing + "\nran",
		"while cd missing; do echo no; done; echo ran":   missing + "\nran",
		"x=$(cd missing && pwd); echo ran":               missing + "\nran",
		"cd missing & wait; echo ran":                    missing + "\nran",
		"cd sub; cat a.txt | head -1; cd ..; echo ran":   "",
		"cd sub && cd missing 2>/dev/null || echo again": "again",
	} {
		out := f.run(command)
		if want == "" {
			if !strings.HasSuffix(out, "\nran") {
				t.Errorf("%s:\n%s", command, out)
			}
			continue
		}
		expect(t, out, want)
	}
	// A job that went on in the background ends the same way, its log saying why.
	started := f.call(server.ShellCall{Command: "cd missing; echo ran", Background: true})
	started = started[strings.LastIndex(started, "[job %"):]
	spec, log, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(started, "[job "), "]"), " started; output: ")
	if out := f.run("wait " + spec + "; echo status=$?; cat " + log); !strings.HasSuffix(out, "status=1\n"+missing+"\n[cd missing failed, so nothing after it ran]") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestSandboxConfinesShellAndPrograms(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}
	f := newFixture(t, map[string]string{"a.txt": "inside\n"})
	f.sandbox = true
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"cat " + outside + "/secret.txt", "wc -c " + outside + "/secret.txt", "/usr/bin/cat " + outside + "/secret.txt", "echo x > " + outside + "/new.txt", "cd " + outside} {
		if out := f.run(command); strings.Contains(out, "secret\n") || !strings.Contains(out, "[exit ") {
			t.Errorf("%s: %s", command, out)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Fatal("a write left the sandbox")
	}
	if out := f.run("/usr/bin/cat a.txt"); out != "inside" {
		t.Fatalf("got %s", out)
	}
	// What a program could start another through outside the sandbox, or leave a file in, is not there; nib's own logs are, by their paths.
	expect(t, f.run("/usr/bin/ls -A /run /dev/shm; /usr/bin/printenv DBUS_SESSION_BUS_ADDRESS XDG_RUNTIME_DIR || echo unset"), "/dev/shm:\n\n/run:\nunset")
	shared := fmt.Sprintf("/dev/shm/nib-test-%d", os.Getpid())
	if out := f.run("echo x > " + shared); !strings.Contains(out, "outside the sandbox") {
		t.Errorf("a file in /dev/shm: %s", out)
	}
	if _, err := os.Stat(shared); err == nil {
		_ = os.Remove(shared)
		t.Error("a write to /dev/shm left the sandbox")
	}
	expect(t, f.run("echo x > /dev/null; echo y > /dev/stdout"), "y")
	log, err := f.shell.logs.file(outputKind)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("logged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(log) })
	expect(t, f.run("/usr/bin/cat "+log), "logged")
}

func TestClassifierDecidesFromTheCommandLine(t *testing.T) {
	// Each command line, with the commands that run as nibash's own and how they read.
	cases := map[string][]string{
		"grep -n x a":                   {"B:grep"},
		"grep -P x a":                   {"B:grep"},
		"grep '[a-f0-9_-]*[^A-Z]' a":    {"B:grep"},
		"grep '[^ -~]' a":               {"S:grep"},
		"sed 's/[!-~]//' a":             {"S:sed"},
		"grep -P '\\bx' a":              {"S:grep"},
		"grep x a > out":                nil,
		"grep x a | tr a b":             nil,
		"grep x a | head -1":            {"B:grep", "L:head"},
		"echo $(grep x a)":              nil,
		"grep() { :; }; grep x":         nil,
		"/bin/grep x a":                 nil,
		"head -c 5 a":                   {"B:head"},
		"head -c 5K a":                  {"B:head"},
		"head -c 5T a":                  {"S:head"},
		"head -c 5 a | wc":              {"B:head", "L:wc"},
		"cat a | tail -c 5":             {"B:tail"},
		"{ echo x; cat a; } | tail -c5": {"B:tail"},
		"sed -n 1,5p a":                 {"B:sed"},
		"sed -i s/a/b/ a":               nil,
		"sed s/a/b/ a":                  {"B:sed"},
		"sed N a":                       {"S:sed"},
		"cat a |& head":                 {"B+:cat", "W:head"},
		"cat a 2>&1 | head":             {"B+:cat", "W:head"},
		"cat a 2>&1 | tr a b":           nil,
		"cat a 2>/dev/null | head":      {"B:cat", "L:head"},
		"cat a | head < b":              {"B:head"},
		"tr a b < f | head -2":          {"B:head"},
		"cut -c1-5 a":                   {"B:cut"},
		"cut -f1 a":                     {"B:cut"},
		"cut -z -f1 a":                  {"S:cut"},
		"sed -n 1p a | cut -c1-3":       {"B:sed", "L:cut"},
		"for f in a; do sed -n 1p $f; done | cut -c1": {"B+:sed", "W:cut"},
		`sed -n "$r" a`:                {"B:sed"},
		`sed -n "$r" a | cut -c1`:      {"B+:sed", "W:cut"},
		"{ echo x; cat a; } | head -1": {"B+:cat", "W:head"},
		"{ cat a; } > f | head -1":     {"B:head"},
		"cat a | { head -1; }":         nil,
	}
	for command, want := range cases {
		file, err := parse(command)
		if err != nil {
			t.Fatal(err)
		}
		classify(file, nil)
		var got []string
		syntax.Walk(file, func(node syntax.Node) bool {
			if lit, ok := node.(*syntax.Lit); ok {
				if rest, found := strings.CutPrefix(lit.Value, marker); found {
					got = append(got, rest)
				}
			}
			return true
		})
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%q: nib commands %v, want %v", command, got, want)
		}
	}
}

func parse(command string) (*syntax.File, error) {
	return syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
}

func TestRowsTheSessionHoldsPrintAsMapRowsOrOneMarkerAndStayAnchors(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": numbers + "six\nseven\n"})
	f.markers = true
	first := f.run("cat a.txt")
	tag := tagOf(t, first)
	if !strings.Contains(first, "3:three\n4:four needle") {
		t.Fatalf("the first view prints the rows: %s", first)
	}
	again := f.run("sed -n 1,7p a.txt")
	short := "1~one\n2~two needle\n3~three\n4~four needle\n5~five\n6~six\n7~seven"
	expect(t, again, fmt.Sprintf("[a.txt#%s]\n%s", tag, short))
	if later := f.run("head -n 7 a.txt"); later != fmt.Sprintf("[a.txt#%s]\n%s", tag, short) {
		t.Fatalf("a short held run prints as N~ rows under current numbers: %s", later)
	}
	// A grep match row is what the command is for, so it prints however well the session knows it.
	if out := f.run("grep -n -A3 two a.txt"); !strings.Contains(out, "*2:two needle\n3~three\n4~four needle\n5~five") {
		t.Fatalf("grep: %s", out)
	}
	// The lines a marker stands for stay seen, so an edit anchors on them with no read.
	if _, err := f.engine.Patch(f.tools(), fmt.Sprintf("[a.txt#%s]\nPUT 6:\n+SIX", tag)); err != nil {
		t.Fatalf("edit inside a marker: %v", err)
	}
	f.markers = false
	if out := f.run("sed -n 1,3p a.txt"); !strings.Contains(out, "1:one\n2:two needle\n3:three") {
		t.Fatalf("without markers the rows print: %s", out)
	}
	// A run longer than engine's limit prints as one marker, with the lesson the first time.
	long := newFixture(t, map[string]string{"b.txt": strings.Repeat("line\n", 40)})
	long.markers = true
	long.run("cat b.txt")
	if out := long.run("cat b.txt"); !strings.Contains(out, "\n[lines 1-40 unchanged since you saw them]\n") || !strings.HasSuffix(out, heldLessonText(t, out)) {
		t.Fatalf("a long held run: %s", out)
	}
}

// heldLessonText is the lesson line a first held marker ends with.
func heldLessonText(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(out, "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "[a [lines A-B unchanged since you saw them] row stands for") {
		t.Fatalf("no lesson in %s", out)
	}
	return last
}

// TestTextWithNULBytesAndExtraCarriageReturnsIsShown runs programs whose output one byte once hid whole.
func TestTextWithNULBytesAndExtraCarriageReturnsIsShown(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	expect(t, f.run(`/usr/bin/printf 'compiling\nodd\0byte\nFAILED\n'`), "compiling\nodd\\0byte\nFAILED\n"+nulNote)
	expect(t, f.run("/usr/bin/find . -name a.txt -print0"), "./a.txt\\0\n"+nulNote)
	expect(t, f.run(`/usr/bin/printf 'Error: bad thing\r\r\nnext\r\r\n'`), "Error: bad thing\nnext")
	for _, data := range []string{`\1\2\3\0\0\0\377\376abc`, `h\0e\0l\0l\0o\0\n\0`} {
		if out := f.run("/usr/bin/printf '" + data + "'"); !strings.HasPrefix(out, "[binary output, ") {
			t.Errorf("%s: %q", data, out)
		}
	}
}

func TestBashNibashDoesNotRunIsRefusedBeforeAnythingRan(t *testing.T) {
	f := newFixture(t, nil)
	for command, want := range map[string]string{
		"touch ran; coproc cat":                         "[nothing ran: nibash has no coproc; run it in bash, with bash -c]\n[exit 2]",
		"touch ran; f() { trap 'echo d' DEBUG; }; f":    "[nothing ran: nibash has no DEBUG traps; run it in bash, as a script or with bash <<'EOF']\n[exit 2]",
		"touch ran\ntrap \"echo r\" RETURN\ncoproc cat": "[nothing ran: nibash has no RETURN traps and no coproc; run it in bash, as a script or with bash <<'EOF']\n[exit 2]",
	} {
		expect(t, f.run(command), want)
	}
	if _, err := os.Stat(filepath.Join(f.directory, "ran")); err == nil {
		t.Error("part of a refused command ran")
	}
	expect(t, f.run("trap - DEBUG; trap -p DEBUG; echo coproc"), "coproc")
}

func TestGrepSaysWhenItsIncludeHoldsBracesOnlyTheShellReads(t *testing.T) {
	f := newFixture(t, map[string]string{"d/a.go": "x\n", "d/b.md": "x\n"})
	expect(t, f.run("grep -rl x --include='*.{go,md}' d"), "[grep reads no braces: --include='*.{go,md}' takes only files whose names hold them; without the quotes the shell gives grep one --include for each]\n[exit 1]")
	expect(t, f.run("grep -rl x --include=*.{go,md} d"), "d/a.go\nd/b.md")
}

// TestGrepLeavesAFileTooLargeToHoldToTheSystemGrep searches a file of which no row could be an anchor, alone and before another of nib's.
func TestGrepLeavesAFileTooLargeToHoldToTheSystemGrep(t *testing.T) {
	line := strings.Repeat("x", 1023) + "\n"
	f := newFixture(t, map[string]string{"big.log": strings.Repeat(line, engine.TextLimit/1024) + "needle one\nneedle two\n"})
	expect(t, f.run("grep -n needle big.log"), "8193:needle one\n8194:needle two")
	expect(t, f.run("grep -n needle big.log | head -1 | cut -d: -f1"), "8193")
}
