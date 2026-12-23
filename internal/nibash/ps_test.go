package nibash

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/platform"
)

// process starts a process with the command line words in folder, which waits, or spins, until the test ends, and returns its number.
func (f *fixture) process(folder, how string, words ...string) string {
	f.t.Helper()
	if runtime.GOOS == "windows" {
		f.t.Skip("ps is Unix's")
	}
	folder = filepath.Join(f.directory, folder)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		f.t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := &exec.Cmd{Path: binary, Args: words, Dir: folder, Env: append(os.Environ(), waits+"="+how)}
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return strconv.Itoa(cmd.Process.Pid)
}

// javaWords is a command line of java's as build tools write them, for what it runs.
func javaWords(runs ...string) []string {
	words := []string{"/opt/jdk/bin/java", "--add-opens=java.base/java.lang=ALL-UNNAMED", "--add-opens", "java.base/java.util=ALL-UNNAMED", "-Xmx4g",
		"-Dapp.name=kamille", "-cp", "/lib/one.jar:/lib/two.jar"}
	if platform.SeesProcesses {
		// ps shows neither where this word ends nor its line break; the process's own words do.
		words = append(words, "-Dapp.title=heap 7168\njava")
	}
	return append(words, runs...)
}

func TestPsNamesWhatAProcessRunsRatherThanItsOptions(t *testing.T) {
	f := newFixture(t, nil)
	java := f.process("a", "waits", javaWords("org.example.Main", "serve")...)
	jar := f.process("a", "waits", javaWords("-jar", "/srv/shop.jar")...)
	python := f.process("a", "waits", "/usr/bin/python3", "-u", "check.py")
	list := "ps -o pid,args -p " + java + "," + jar + "," + python
	expect(t, sorted(f.run(list), java, jar, python),
		"PID "+psHeader(t)+"\n"+java+" java … org.example.Main serve\n"+jar+" java … -jar /srv/shop.jar\n"+python+" python3 -u check.py")
	// cut takes its width from the short line, whose identity fills it, and grep, rg and head pass the line on.
	expect(t, f.run(list+" | grep Main | cut -c1-"+strconv.Itoa(len(java)+19)+" | head -3"), java+" java … org.example")
	expect(t, f.run(list+" | cut -c1-2000 | rg Main"), java+" java … org.example.Main serve")
	// What a grep found only among the options left out prints, so its row tells why it is there.
	expect(t, f.run(list+" | grep serve | grep kamille"), java+" java … -Dapp.name=kamille … org.example.Main serve")
	expect(t, f.run(list+" | grep shop | rg two.jar"), jar+" java …two.jar … -jar /srv/shop.jar")
	expect(t, f.run(list+" | grep opt/jdk | grep serve"), java+" java … org.example.Main serve")
	// Whatever is no command of nib's gets ps's own lines, as does a file, and a line changed another way prints as it is.
	real, err := exec.Command("ps", "-o", "pid,args", "-p", java).Output()
	if err != nil {
		t.Fatal(err)
	}
	expect(t, f.run("ps -o pid,args -p "+java+" | awk 1"), strings.TrimSuffix(string(real), "\n"))
	f.run("ps -o pid,args -p " + java + " > listing")
	if written, _ := os.ReadFile(filepath.Join(f.directory, "listing")); string(written) != string(real) {
		t.Errorf("into a file: %q", written)
	}
	if out := f.run(list + " | grep -n Main"); !strings.Contains(out, "--add-opens=java.base") {
		t.Errorf("a numbered line is no longer ps's: %q", out)
	}
	expect(t, f.run("x=$(ps -o args= -p "+python+"); echo \"$x\""), "/usr/bin/python3 -u check.py")
	expect(t, f.run("ps -o args= -p "+python), "python3 -u check.py")
}

// psHeader is what ps calls a command line's column.
func psHeader(t *testing.T) string {
	out, err := exec.Command("ps", "-o", "args", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Skip(err)
	}
	return strings.Fields(string(out))[0]
}

// sorted is ps's output with the rows of the processes in the order given, as ps sorts them by number.
func sorted(out string, pids ...string) string {
	lines := strings.Split(out, "\n")
	result := lines[:1:1]
	for _, pid := range pids {
		for _, line := range lines[1:] {
			if strings.HasPrefix(line, pid+" ") {
				result = append(result, line)
			}
		}
	}
	return strings.Join(result, "\n")
}

func TestPsTellsProcessesAlikeApartByTheirFolders(t *testing.T) {
	if !platform.SeesProcesses {
		t.Skip("only Linux tells nib where a process works")
	}
	f := newFixture(t, nil)
	t.Setenv("HOME", f.directory)
	one, two := f.process("lanes/one", "waits", javaWords("org.example.Daemon")...), f.process("lanes/two", "waits", javaWords("org.example.Daemon")...)
	other := f.process("lanes/two", "waits", javaWords("org.example.Other", filepath.Join(f.directory, "notes.md"))...)
	list := "ps -o pid=,args= -p " + one + "," + two + "," + other
	rows := []string{one + " java … org.example.Daemon  (in ~/lanes/one)", two + " java … org.example.Daemon  (in ~/lanes/two)", other + " java … org.example.Other ~/notes.md"}
	expect(t, sorted("\n"+f.run(list), one, two, other), "\n"+strings.Join(rows, "\n"))
	// Only the rows that print count.
	expect(t, f.run(list+" | grep Daemon | grep "+one), one+" java … org.example.Daemon")
	// Within a cut's width the folder gives way first, down to its last part, and then the command.
	line := len(one) + 26
	for width, want := range map[int]string{
		line + 18: "org.example.Daemon  (in ~/lanes/one)", line + 17: "org.example.Daemon  (in …/one)", line + 12: "org.example.Daemon  (in …/one)",
		line + 9: "org.example.Dae  (in …/one)", 20: "org.example.Daemon"[:20-len(one)-8],
	} {
		out := f.run(list + " | grep Daemon | cut -c1-" + strconv.Itoa(width))
		expect(t, sorted("\n"+out, one, two), "\n"+one+" java … "+want+"\n"+two+" java … "+strings.ReplaceAll(want, "/one)", "/two)"))
	}
	expect(t, sorted("\n"+f.run("ps -o pid=,args= -p "+two+","+other), two, other), "\n"+two+" java … org.example.Daemon\n"+rows[2])
}

func TestPsShowsNoSecrets(t *testing.T) {
	f := newFixture(t, nil)
	pid := f.process("", "waits", "/srv/app", "http://host/setup?setup_token=abcdEFGH12345678", "--password", "hunter2hunter2")
	expect(t, f.run("ps -o args= -p "+pid), "/srv/app http://host/setup?setup_token=[redacted] --password [redacted]")
	expect(t, f.run("ps -o args= -p "+pid+" | cut -c1-44"), "/srv/app http://host/setup?setup_token=[reda")
}

func TestAModelReadsPsAsItPrints(t *testing.T) {
	p, _ := preparePs("ps", []string{"-eo", "pid,args"})
	reader := &psReader{plan: p.(*psPlan)}
	s := &sink{}
	s.Write([]byte("before\n"))
	s.add(reader.read("    PID COMMAND"))
	for i := range 300 {
		s.add(reader.read(fmt.Sprintf("%7d /opt/jdk/bin/java -Xmx4g -cp /lib/one.jar org.example.Main --port %d --token abcdEFGH%08d", 5000000+i, i, i)))
	}
	summary := &fakeSummarizer{summarize: func(decider.SummaryInput) decider.Summary {
		return decider.Summary{Text: "All alike.", Ranges: [][2]int{{102, 102}}}
	}}
	out := renderSink(t, s, decision{decider: &fakeDecider{kind: decider.Keywords}, summarizer: summary, purpose: "which run"})
	if len(summary.asked) != 1 {
		t.Fatalf("asked %d times: %s", len(summary.asked), out)
	}
	in := summary.asked[0]
	if in.Log[0] != "before" || in.Log[1] != "PID COMMAND" || in.Log[101] != "5000099 java … org.example.Main --port 99 --token [redacted]" {
		t.Errorf("the model reads %q", in.Log[:2:2])
	}
	for _, text := range append([]string{out, fmt.Sprint(in.Entries)}, in.Log...) {
		if strings.Contains(text, "EFGH") || strings.Contains(text, "one.jar") {
			t.Fatalf("got %.300q", text)
		}
	}
	if !strings.Contains(out, "102|5000099 java … org.example.Main --port 99 --token [redacted]") {
		t.Errorf("the line it points at: %s", out)
	}
}

func TestPsTakesTheFormsWhoseColumnsItKnows(t *testing.T) {
	header := "    PID %CPU COMMAND"
	for _, c := range []struct{ args, header, line, want string }{
		{"-eo pid,pcpu,args", header, "   4246  3.5 /usr/bin/java -Xmx1g a.b.Main x", "4246 3.5 java … a.b.Main x"},
		{"axo pid,pcpu,command", header, "   4246  3.5 /usr/bin/java -Xmx1g a.b.Main x", "4246 3.5 java … a.b.Main x"},
		{"-A -o pid,%cpu --format=cmd", header, "   4246  3.5 /usr/bin/node /srv/x.js", "4246 3.5 node /srv/x.js"},
		{"-C java -opid,etime:20,args --sort -rss", header, "   4246             03:15 java -cp a b", "4246 03:15 java … b"},
		{"aux", "USER         PID %CPU %MEM    VSZ   RSS TTY      STAT START   TIME COMMAND",
			"skerit      4246  3.5  1.2 746 7988 ?        SNsl Dec22   6:49 /usr/sbin/ssh host", "skerit 4246 3.5 1.2 746 7988 ? SNsl Dec22 6:49 ssh host"},
		{"-ef", "UID          PID    PPID  C STIME TTY          TIME CMD", "root          1       0  0 12:44 ?        00:00:03 /sbin/init splash", "root 1 0 0 12:44 ? 00:00:03 init splash"},
		{"-eo lstart,pid,args", "x", "wo dec 23 12:45:45 2026    4246 java -Xmx1g -jar x.jar", "wo dec 23 12:45:45 2026 4246 java … -jar x.jar"},
		{"-eo start,pid,args", "x", "  Dec 22    4246 java -jar x.jar", "Dec 22 4246 java -jar x.jar"},
		{"-eo start,pid,args", "x", "12:45:45    4246 java -version", "12:45:45 4246 java -version"},
		{"-e -o pid= -o args=", "", "  17 [kworker/0:1-events]", "17 [kworker/0:1-events]"},
		{"--no-headers -eo pid,args", "", "  17 -bash", "17 -bash"},
		{"h -eo args", "", "/usr/lib/jvm/bin/java @/tmp/options -p /mods -m app/a.b.Main", "java … -m app/a.b.Main"},
		// A row that does not fit the columns stays as it is.
		{"-eo pid,pcpu,args", header, "  oops  3.5 java -cp a b", "  oops  3.5 java -cp a b"},
	} {
		p, err := preparePs("ps", strings.Fields(c.args))
		if err != nil {
			t.Errorf("ps %s: %v", c.args, err)
			continue
		}
		reader := &psReader{plan: p.(*psPlan)}
		if c.header != "" {
			if r := reader.read(c.header); !r.isProcess() || r.process.shown(nil) != strings.Join(strings.Fields(c.header), " ") {
				t.Errorf("ps %s: its header prints as %+v", c.args, r)
			}
		}
		r := reader.read(c.line)
		got := r.text
		if r.isProcess() {
			got = r.process.shown(nil)
		}
		if got != c.want || r.text != c.line {
			t.Errorf("ps %s: %q\n got %q\nwant %q", c.args, c.line, got, c.want)
		}
	}
	// Forms without a command line at the end, of columns whose words nib cannot count, or that print something else.
	for _, args := range []string{"-o pid,etime", "-o args,pid", "-eo comm,args", "-eo pid=NUMBER,args", "-ef --forest", "axf", "-eH", "L", "-V", "--help", "h", "-o", "-eo pid,args -O rss"} {
		if _, err := preparePs("ps", strings.Fields(args)); err == nil {
			t.Errorf("ps %s is taken", args)
		}
	}
	// A header with a column nib does not know leaves every row as it is.
	p, _ := preparePs("ps", nil)
	reader := &psReader{plan: p.(*psPlan)}
	for _, line := range []string{"  PID WINPID COMMAND", "  1   2 /usr/bin/bash"} {
		if r := reader.read(line); r.process != nil {
			t.Errorf("%q is read as a process", line)
		}
	}
}

func TestPsInTheSandboxDoesNotTellWhereProcessesWork(t *testing.T) {
	if !platform.SeesProcesses {
		t.Skip("the sandbox is Linux's")
	}
	f := newFixture(t, nil)
	one, two := f.process("one", "waits", javaWords("org.example.Daemon")...), f.process("two", "waits", javaWords("org.example.Daemon")...)
	f.sandbox = true
	out := f.run("ps -o pid=,args= -p " + one + "," + two)
	if strings.Contains(out, "bwrap") {
		t.Skip(out)
	}
	expect(t, sorted("\n"+out, one, two), "\n"+one+" java … org.example.Daemon\n"+two+" java … org.example.Daemon")
}

func TestDescriptionNamesBusyWhereNibHasIt(t *testing.T) {
	f := newFixture(t, nil)
	if got := strings.Contains(f.shell.Description(), "busy DIR"); got != platform.SeesProcesses {
		t.Errorf("busy in the description: %v", got)
	}
	if strings.Contains(New(f.engine, true).Description(), "busy") {
		t.Error("the sandbox hides where processes work")
	}
}
