package nibash

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

func TestOnlyAMachineThatHardlyDoesAnythingIsOverloaded(t *testing.T) {
	for name, given := range map[string]struct {
		machine platform.Machine
		want    bool
	}{
		"idle":                             {platform.Machine{Cores: 16, Load: "0.40 0.90 1.10"}, false},
		"a few builds":                     {platform.Machine{Cores: 16, Load: "48.85 40.00 30.00", WaitsForCPU: 99}, false},
		"slow, but at work":                {platform.Machine{Cores: 16, Load: "69.12 63.69 45.06", WaitsForCPU: 100, WaitsForDisk: 15}, false},
		"memory short, little to do":       {platform.Machine{Cores: 16, Load: "3.00 2.00 1.00", WaitsForMemory: 90}, false},
		"swapping":                         {platform.Machine{Cores: 16, Load: "150.37 52.64 28.23", WaitsForDisk: 74, WaitsForMemory: 62}, true},
		"far too many programs":            {platform.Machine{Cores: 16, Load: "96.00 70.00 40.00", WaitsForCPU: 100}, true},
		"over, the load still high":        {platform.Machine{Cores: 16, Load: "120.00 90.00 60.00", WaitsForCPU: 12}, false},
		"a kernel that counts none":        {platform.Machine{Cores: 16, Load: "150.00 90.00 60.00"}, true},
		"a small machine":                  {platform.Machine{Cores: 2, Load: "12.50 9.00 6.00", WaitsForCPU: 97}, true},
		"a Mac, far too many programs":     {platform.Machine{Cores: 8, Load: "52.10 30.00 20.00", LoadNow: 55}, true},
		"a Mac at a few builds":            {platform.Machine{Cores: 8, Load: "30.00 20.00 10.00", LoadNow: 34}, false},
		"a Mac, the load still high":       {platform.Machine{Cores: 8, Load: "60.00 40.00 20.00", LoadNow: 3.1}, false},
		"a Mac, one build of many goes on": {platform.Machine{Cores: 8, Load: "60.00 40.00 20.00", LoadNow: 16}, false},
		"a Mac, a short burst":             {platform.Machine{Cores: 8, Load: "12.00 5.00 4.00", LoadNow: 90}, false},
		"a Mac out of memory":              {platform.Machine{Cores: 8, Load: "5.10 4.00 3.00", LoadNow: 4, MemoryOut: true}, true},
		"a system that tells nothing":      {platform.Machine{}, false},
	} {
		if _, got := overloaded(given.machine); got != given.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestAnAgentIsToldOfAnOverloadedMachineOnceInAWhile(t *testing.T) {
	f := newFixture(t, nil)
	now, measured := time.Unix(1000, 0), 0
	m := platform.Machine{Cores: 16, Load: "20.00 9.00 6.00", WaitsForCPU: 100}
	f.shell.overload = &overload{read: func() (platform.Machine, bool) { return m, true }, now: func() time.Time { return now }, every: time.Hour, told: map[string]time.Time{},
		most: func() string { measured++; return ", the most of it used in ~/shop (java ×12)" }}
	as := func(session string) string {
		t.Helper()
		tools := f.tools()
		tools.Session = session
		result, err := f.shell.Run(context.Background(), "session", server.ShellCall{Command: "echo hi"}, tools)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text
	}
	const told = "hi\n[the machine is overloaded, so hardly anything gets done: load 150 on 16 cores, the most of it used in ~/shop (java ×12). Start nothing heavy until that is over, and stop what you run that can wait]"
	expect(t, as("a"), "hi")
	if measured != 0 {
		t.Error("a machine that works must not be measured")
	}
	m.Load = "150.37 52.64 28.23"
	expect(t, as("a"), told)
	expect(t, as("a"), "hi")
	expect(t, as("b"), told)
	if measured != 1 {
		t.Errorf("two agents told at once share what was measured, not %d times", measured)
	}
	now = now.Add(overloadAgain - time.Second)
	expect(t, as("a"), "hi")
	now = now.Add(time.Second)
	expect(t, as("a"), told)
	if measured != 2 {
		t.Errorf("measured %d times", measured)
	}
	now, m.Load = now.Add(time.Hour), "9.00 60.00 90.00"
	expect(t, as("a"), "hi")
}

func TestARunningCallGoesOnAsAJobOnceTheMachineIsOverloaded(t *testing.T) {
	f := newFixture(t, nil)
	var busy atomic.Bool
	o := &overload{now: time.Now, every: 20 * time.Millisecond, told: map[string]time.Time{}, most: func() string { return "" },
		read: func() (platform.Machine, bool) {
			if busy.Load() {
				return platform.Machine{Cores: 16, Load: "150.00 50.00 20.00", WaitsForMemory: 80}, true
			}
			return platform.Machine{Cores: 16, Load: "20.00 9.00 6.00", WaitsForCPU: 100}, true
		}}
	f.shell.overload = o
	const note = "[the machine is overloaded, so hardly anything gets done: load 150 on 16 cores. Start nothing heavy until that is over, and stop what you run that can wait]"
	expect(t, f.run("sleep 0.2; echo done"), "done")

	// Calls sent together all return, one of them with the note, though the machine gets so only as they run.
	answers := make([]string, 3)
	began := time.Now()
	var wait sync.WaitGroup
	for i := range answers {
		wait.Go(func() { answers[i] = f.run(fmt.Sprintf("echo before %d; sleep 1.5; echo after %d", i, i)) })
	}
	time.Sleep(100 * time.Millisecond)
	busy.Store(true)
	wait.Wait()
	if took := time.Since(began); took > 1200*time.Millisecond {
		t.Errorf("the calls returned after %v", took)
	}
	told := 0
	for i, answer := range answers {
		if !strings.HasPrefix(answer, fmt.Sprintf("before %d\n", i)) || !strings.Contains(answer, "[nibash: still running after 0s on an overloaded machine; it goes on as job %") || strings.Contains(answer, "after "+fmt.Sprint(i)+"\n") {
			t.Errorf("got %q", answer)
		}
		told += strings.Count(answer, note)
	}
	if told != 1 {
		t.Errorf("told %d times: %q", told, answers)
	}
	// The agent knows, so what it waits for next runs to its end, and nothing of the jobs is lost.
	expect(t, f.run("wait; echo waited"), "waited")
	logs := f.run("cat " + strings.Join(regexp.MustCompile(`output: (\S+);`).FindStringSubmatch(answers[0])[1:], ""))
	if !strings.Contains(logs, "before 0") || !strings.Contains(logs, "after 0") {
		t.Errorf("the job's log: %q", logs)
	}

	// A call that only waits stops waiting, and its job goes on.
	busy.Store(false)
	f.run("sleep 30 &")
	o.mu.Lock()
	clear(o.told)
	o.mu.Unlock()
	busy.Store(true)
	if out := f.run("wait"); !regexp.MustCompile(`^` + regexp.QuoteMeta(note) + `\n\[job %\d+ still running after 0s; wait %\d+ again\]$`).MatchString(out) {
		t.Errorf("got %q", out)
	}
	f.run("kill $(jobs -p)")
}

func TestTheOverloadNamesWhereMostIsUsed(t *testing.T) {
	f := busyFixture(t)
	program := func(folder, name string, weight float64) user {
		return user{folder: folder, words: []string{name}, weight: weight}
	}
	shop := filepath.Join(f.directory, "shop")
	expect(t, mostOf(placesOf([]user{program("", "kswapd", 1), program(shop, "javac", 5), program(shop, "javac", 4), program(shop, "node", 2)})),
		", the most of it used in ~/shop (javac ×2, node)")
	expect(t, mostOf(placesOf([]user{program("", "ffmpeg", 5), program(shop, "node", 2)})), ", the most of it used by ffmpeg")
	expect(t, mostOf(nil), "")
	if got := mostNow(); !strings.HasPrefix(got, ", the most of it used ") {
		t.Errorf("this machine: %q", got)
	}
}

func TestAnOverloadWithoutAViewOfTheProcessesNamesNoFolder(t *testing.T) {
	f := newFixture(t, nil)
	m := platform.Machine{Cores: 8, Load: "52.10 30.00 20.00", LoadNow: 55}
	f.shell.overload = &overload{read: func() (platform.Machine, bool) { return m, true }, now: time.Now, every: time.Hour, told: map[string]time.Time{}}
	expect(t, f.run("echo hi"), "hi\n[the machine is overloaded, so hardly anything gets done: load 52 on 8 cores. Start nothing heavy until that is over, and stop what you run that can wait]")
	clear(f.shell.overload.told)
	m = platform.Machine{Cores: 8, Load: "5.10 4.00 3.00", LoadNow: 4, MemoryOut: true}
	expect(t, f.run("echo hi"), "hi\n[the machine is overloaded, so hardly anything gets done: its memory has run out, load 5 on 8 cores. Start nothing heavy until that is over, and stop what you run that can wait]")
}

func TestAShellTellsOfTheMachineWhereTheSystemDoesButNotInTheSandbox(t *testing.T) {
	if New(nil, true).Overseeing().overload != nil {
		t.Error("the sandbox hides what else the machine does")
	}
	o := New(nil, false).Overseeing().overload
	if want := runtime.GOOS == "linux" || runtime.GOOS == "darwin"; (o != nil) != want {
		t.Fatalf("on %s: told %v", runtime.GOOS, o != nil)
	}
	// Without processes to see, measuring them would only keep the agent waiting.
	if o != nil && (o.most != nil) != platform.SeesProcesses {
		t.Errorf("measures processes: %v", o.most != nil)
	}
}
