package nibash

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/server"
)

// limits sets the spill's limits for one test.
func limits(t *testing.T, bytes, lines, end, log int) {
	t.Helper()
	wasBytes, wasLines, wasEnd, wasLog := heldBytes, heldLines, endBytes, logLimit
	t.Cleanup(func() { heldBytes, heldLines, endBytes, logLimit = wasBytes, wasLines, wasEnd, wasLog })
	heldBytes, heldLines, endBytes, logLimit = bytes, lines, end, log
}

var spilledNote = regexp.MustCompile(`^\[nibash: (\S+) rows shown of (\S+) log lines; log lines? (\d+)(?:-(\d+))? left out; .*whole output: (\S+)\]$`)

// Whatever pieces it comes in, spilled output shows its first and last lines as they are, names exactly the lines between, and its log holds all.
func TestSpilledOutputShowsItsEndsAndNamesTheRest(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	for round := range 200 {
		limits(t, 20_000+random.IntN(20_000), 100_000, 9000+random.IntN(9000), 64<<20)
		logs := &logDirectory{path: t.TempDir()}
		s := &sink{logs: logs}
		var want []string
		pending := ""
		write := func() {
			for len(pending) > 0 {
				n := min(len(pending), 1+random.IntN(3000))
				s.Write([]byte(pending[:n]))
				pending = pending[n:]
			}
		}
		for i := range 3000 + random.IntN(3000) {
			line := fmt.Sprintf("line %d of round %d", i+1, round)
			want = append(want, line)
			if random.IntN(20) == 0 {
				write()
				s.add(record{text: line})
				continue
			}
			pending += line + "\n"
		}
		write()
		if random.IntN(2) == 0 {
			want = append(want, "the end")
			s.Write([]byte("the end"))
		}
		out := strings.Split(s.render(engine.New(), &engine.Context{Ctx: context.Background(), Directory: t.TempDir(), Session: "s"}, logs, decision{}), "\n")
		note := -1
		var m []string
		for i, line := range out {
			if m = spilledNote.FindStringSubmatch(line); m != nil {
				note = i
				break
			}
		}
		if note < 0 {
			t.Fatalf("round %d: no note in %d rows: %.300q", round, len(out), out)
		}
		from, _ := strconv.Atoi(m[3])
		to, _ := strconv.Atoi(m[4])
		if note != headRows || len(out)-note-1 != tailRows || m[1] != "300" || m[2] != thousands(len(want)) {
			t.Fatalf("round %d: %d rows, then %s, then %d rows, of %d lines", round, note, out[note], len(out)-note-1, len(want))
		}
		if from != headRows+1 || to != len(want)-tailRows || strings.Join(out[:note], "\n") != strings.Join(want[:from-1], "\n") || strings.Join(out[note+1:], "\n") != strings.Join(want[to:], "\n") {
			t.Fatalf("round %d: %s, of %d lines, ends %q", round, out[note], len(want), out[len(out)-1])
		}
		data, err := os.ReadFile(m[5])
		if err != nil || strings.TrimSuffix(string(data), "\n") != strings.Join(want, "\n") {
			t.Fatalf("round %d: the log holds %d bytes: %v", round, len(data), err)
		}
	}
}

// peak runs f and returns how far the heap grew meanwhile, in MB.
func peak(f func()) uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	before, most := stats.HeapAlloc, uint64(0)
	done, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
				var stats runtime.MemStats
				runtime.ReadMemStats(&stats)
				most = max(most, stats.HeapAlloc)
			}
		}
	}()
	f()
	close(done)
	<-sampled
	return (most - min(most, before)) >> 20
}

// Each of these took nib gigabytes, or all there was.
func TestRunawayOutputDoesNotFillMemory(t *testing.T) {
	limits(t, heldBytes, heldLines, endBytes, 8<<20)
	was := lineBytes
	lineBytes = 8 << 20
	t.Cleanup(func() { lineBytes = was })
	f := newFixture(t, nil)
	for command, want := range map[string]string{
		"yes | head -c 10000000":                            " rows shown of 5,000,000 log lines; log lines ",
		"seq 1 5000000 | tail -n 3":                         "4999998\n4999999\n5000000\n[4,999,997 earlier lines in ",
		"yes | head -c 30000001 | tail -c 5":                "y\ny\ny\n[14,999,998 earlier lines in ",
		"yes | head -c 30000000 | tail -c +29999997":        "y\ny",
		"x=$(yes); echo status $?, ${#x} characters":        "nibash: yes was ended: a command substitution holds at most 8 MiB of a program's output\nstatus 141, ",
		"head -c 20000000 /dev/zero | tr '\\0' x | tail -1": "tail: its input has a line longer than 8 MiB, more than nibash's own tail holds",
	} {
		started := time.Now()
		var out string
		grown := peak(func() { out = f.run(command) })
		if grown > 300 || time.Since(started) > time.Minute || !strings.Contains(out, want) {
			t.Errorf("%s: %d MB, %s, got %.600s", command, grown, time.Since(started).Round(time.Second), out)
		}
	}
}

func TestACallThatSpilledGoesOnAsAJobWithItsWholeLog(t *testing.T) {
	limits(t, 5000, 100_000, 2000, 1<<20)
	f := newFixture(t, nil)
	timeout := 1500
	out := f.call(server.ShellCall{Command: "seq 1 5000; sleep 3; echo later", Timeout: &timeout})
	m := regexp.MustCompile(`goes on as job %1, output: (\S+);`).FindStringSubmatch(out)
	if m == nil || !strings.HasPrefix(out, "1\n2\n") || !strings.Contains(out, "\n4999\n5000\n") {
		t.Fatalf("got %.600s", out)
	}
	expect(t, f.run("wait %1; echo status=$?"), "status=0")
	var want strings.Builder
	for i := range 5000 {
		fmt.Fprintln(&want, i+1)
	}
	if data, err := os.ReadFile(m[1]); err != nil || string(data) != want.String()+"later\n" {
		t.Fatalf("the job's log holds %d bytes: %v", len(data), err)
	}
}
