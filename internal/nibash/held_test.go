package nibash

import (
	"runtime"
	"testing"
)

// A session with a long job runs hundreds of calls beside it, and each one's output, held as long as the job, took a gigabyte.
func TestAnEndedCallsOutputIsLetGoOfWhileAnOlderJobRuns(t *testing.T) {
	f := newFixture(t, nil)
	f.run("sleep 600 &")
	live := func() int64 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	before := live()
	const calls = 30
	for range calls {
		// The first job goes on, holding its call; the second ends, and stays in the table.
		f.run("sleep 600 & true & yes 'a line of some length, as a build prints them by the thousand' | head -n 15000")
	}
	if grew := live() - before; grew > calls<<20/4 {
		t.Errorf("%d calls of some 1 MB left %d KB behind", calls, grew>>10)
	}
}
