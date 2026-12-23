package nibash

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/platform"
)

func busyFixture(t *testing.T) *fixture {
	if !platform.SeesProcesses {
		t.Skip("busy needs Linux")
	}
	f := newFixture(t, nil)
	t.Setenv("HOME", f.directory)
	return f
}

var machineRow = regexp.MustCompile(`^load [\d.]+ [\d.]+ [\d.]+ on \d+ cores, \d+% busy now; \S+[MG] of \S+[MG] memory available(, \S+ of \S+ swap used)?` +
	`(; programs waited for (the disk|memory) \d+% of the last 10 s)*; up \w+$`)

func TestBusyFolderListsTheProcessesWorkingThereTheOneThatUsesMostFirst(t *testing.T) {
	f := busyFixture(t)
	idle := f.process("lane", "waits", "/usr/bin/node", "server.js", "--token", "abcdefgh12345678")
	busy := f.process("lane/sub", "spins", javaWords("org.example.Main")...)
	f.process("other", "waits", "elsewhere")
	lines := strings.Split(f.run("busy lane"), "\n")
	if len(lines) != 5 || !machineRow.MatchString(lines[0]) {
		t.Fatalf("got %q", lines)
	}
	if !regexp.MustCompile(`^~/lane: 2 processes, \d+% CPU, \d+M$`).MatchString(lines[1]) || lines[2] != "PID CPU% MEM AGE COMMAND" {
		t.Errorf("got %q", lines[1:3])
	}
	spinning := regexp.MustCompile(`^` + busy + ` ([1-9]\d+) (\d+M|<1M) \d+s java … org\.example\.Main  \(in sub\)$`)
	if !spinning.MatchString(lines[3]) {
		t.Errorf("the one that spins: %q", lines[3])
	}
	if !regexp.MustCompile(`^` + idle + ` \d (\d+M|<1M) \d+s node server\.js --token \[redacted\]$`).MatchString(lines[4]) {
		t.Errorf("the one that waits: %q", lines[4])
	}
	if err := os.Mkdir(filepath.Join(f.directory, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := f.run("busy empty nowhere")
	if !strings.Contains(out, "no process works in ~/empty") || !strings.Contains(out, "busy: nowhere: no such folder") || !strings.Contains(out, "exit 1") {
		t.Errorf("got %q", out)
	}
}

func TestBusyShowsTheMachineByFolderWhereverItsOutputGoes(t *testing.T) {
	f := busyFixture(t)
	out := f.run("busy")
	lines := strings.Split(out, "\n")
	if len(lines) < 4 || !machineRow.MatchString(lines[0]) || lines[1] != "CPU% (100 is a core) MEM PROCESSES FOLDER: MAIN PROGRAMS" {
		t.Fatalf("got %q", lines)
	}
	place := regexp.MustCompile(`^\d+ (0M|<1M|[\d.]+[MG]) \d+ (elsewhere|(rest of )?[~/].*): \S`)
	for _, line := range lines[2 : len(lines)-1] {
		if !place.MatchString(line) {
			t.Errorf("row %q", line)
		}
	}
	if lines[len(lines)-1] != "[busy FOLDER lists the processes of one, with their PIDs]" {
		t.Errorf("the first time says what else it does: %q", lines[len(lines)-1])
	}
	if out := f.run("busy"); strings.Contains(out, "[busy FOLDER") {
		t.Errorf("and only then: %q", out)
	}
	if out := f.run("busy | awk 'NR == 1'; x=$(busy); echo \"$x\" | head -1; busy > out.txt; head -1 out.txt"); strings.Count(out, "load ") != 3 {
		t.Errorf("through a program, $(...) and a file: %q", out)
	}
	if out := f.run("busy --help"); !strings.Contains(out, "busy FOLDER...") || !strings.Contains(out, "exit 2") {
		t.Errorf("got %q", out)
	}
}

func TestBusyIsRefusedInTheSandboxAndGivesWayToAProgramOfThatName(t *testing.T) {
	f := busyFixture(t)
	f.write("bin/busy", "#!/bin/sh\necho mine\n")
	if err := os.Chmod(filepath.Join(f.directory, "bin/busy"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", filepath.Join(f.directory, "bin")+":"+path)
	expect(t, f.run("busy"), "mine")
	t.Setenv("PATH", path)
	f.sandbox = true
	if out := f.run("busy"); !strings.Contains(out, "works, which the sandbox hides") {
		t.Errorf("got %q", out)
	}
}

func TestPlacesGiveARowToWhatUsesAPartOfTheMachineAndTheRestToTheFolderAbove(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "work/game/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "work/game/.git/HEAD"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	at := func(folder string, weight float64, words ...string) user {
		if folder != "" {
			folder = filepath.Join(root, folder)
		}
		return user{folder: folder, weight: weight, cpu: 100 * weight, Process: platform.Process{Memory: 1 << 30, Name: "kworker"}, words: words}
	}
	var rows []string
	for _, p := range placesOf([]user{
		// A repository is one place, whatever folder of it a process works in.
		at("work/game/art/models", 0.2, "python3", "-u", "walk.py"), at("work/game/art/scenes", 0.2, "python3", "walk.py"), at("work/game", 0.01, "bash"),
		// Small ones count together for the folder above them.
		at("work/a", 0.05, "nib"), at("work/b", 0.05, "nib"), at("work/c", 0.05, "claude"),
		at("work/lanes/big", 0.3, "java", "-Xmx1g", "org.example.Main"),
		at("", 0.1),
	}) {
		rows = append(rows, strings.ReplaceAll(p.line(), root, "ROOT"))
	}
	want := []string{"41 3.0G 3 ROOT/work/game: python3 walk.py ×2", "30 1.0G 1 ROOT/work/lanes/big: java Main", "15 3.0G 3 rest of ROOT/work: nib ×2, claude", "10 1.0G 1 elsewhere: [kworker]"}
	expect(t, strings.Join(rows, "\n"), strings.Join(want, "\n"))
	if placesOf(nil) != nil {
		t.Error("no processes, no places")
	}
}

func TestProgramNamesSayWhatAnInterpreterRuns(t *testing.T) {
	for line, want := range map[string]string{
		"/usr/lib/firefox/firefox -contentproc": "firefox", "/usr/local/bin/node --inspect /srv/tools/zenit-dev build": "node zenit-dev",
		"/opt/uv/bin/python3.14 -m zemble.daemon run": "python3.14 zemble.daemon", "bash -c while": "bash", "-bash": "-bash", "fish": "fish",
		"/jdk/bin/java -cp a:b org.gradle.GradleDaemon 9.8": "java GradleDaemon", "java -Xmx1g -jar /srv/shop-1.0.jar": "java shop-1.0.jar", "java -version": "java",
	} {
		if got := programName(strings.Fields(line), "x"); got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
	// A program's own title is one word.
	for title, want := range map[string]string{"nginx: worker process": "nginx", "postgres: test db idle": "postgres", "/usr/bin/foo --all in one": "foo"} {
		if got := programName([]string{title}, "x"); got != want {
			t.Errorf("%q: %q, want %q", title, got, want)
		}
	}
}

func TestAmountsAndAgesAreShort(t *testing.T) {
	for n, want := range map[int64]string{0: "0M", 5000: "<1M", 312 << 20: "312M", 1023 << 20: "1.0G", 4710 << 20: "4.6G", 61 << 30: "61G"} {
		if got := inMemory(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
	for d, want := range map[time.Duration]string{42 * time.Second: "42s", 190 * time.Second: "3m10s", 171 * time.Minute: "2h51m", 76 * time.Hour: "3d4h"} {
		if got := age(d); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}
