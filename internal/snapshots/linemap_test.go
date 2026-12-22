package snapshots

import (
	"container/list"
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// numbered are n lines, each unlike any other of any seed.
func numbered(n, seed int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("record %d of version %d", i, seed)
	}
	return lines
}

func TestALineMapJoinsEqualLinesInOrder(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	for _, size := range []int{0, 1, 40, 1500} {
		old := numbered(size, 0)
		var current []string
		kept := 0
		for i, line := range old {
			// Repeated lines, changed ones, and ones only one side has.
			switch random.Intn(6) {
			case 0:
				old[i] = "}"
				current = append(current, "}")
				kept++
			case 1:
				current = append(current, "new "+line)
			case 2:
				current = append(current, line, "}")
				kept++
			case 3:
			default:
				current = append(current, line)
				kept++
			}
		}
		mapping, ok := LineMap(old, current)
		if !ok {
			t.Fatalf("%d lines: no map", size)
		}
		pairs, last := 0, 0
		for line := 0; line <= size+1; line++ {
			now, ok := mapping.At(line)
			if !ok {
				continue
			}
			if now <= last || old[line-1] != current[now-1] {
				t.Fatalf("%d lines: line %d maps to %d after %d", size, line, now, last)
			}
			if back, ok := mapping.Back().At(now); !ok || back != line {
				t.Fatalf("%d lines: %d maps back to %d", size, now, back)
			}
			pairs, last = pairs+1, now
		}
		// Every pair counted above can be kept at once, so a longest map holds at least as many.
		if pairs < kept {
			t.Fatalf("%d lines: %d mapped of %d kept", size, pairs, kept)
		}
	}
}

func TestAFileRewrittenWholeIsMappedAtOnceAndADiffOnlyOnce(t *testing.T) {
	old, current := numbered(20_000, 1), numbered(20_000, 2)
	old[9_000], current[11_000] = "the one line kept", "the one line kept"
	started := time.Now()
	mapping, ok := LineMap(old, current)
	if now, held := mapping.At(9_001); !ok || !held || now != 11_001 {
		t.Fatalf("the kept line maps to %d, %v %v", now, held, ok)
	}
	if took := time.Since(started); took > diffTimeout/2 {
		t.Fatalf("took %s", took)
	}
	// The same lines in another order leave nothing out, so the diff gives up; asked again, it does not try again.
	shuffled := numbered(20_000, 1)
	rand.New(rand.NewSource(1)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	if _, ok := LineMap(old, shuffled); ok {
		t.Skip("this machine diffs a shuffled file in time")
	}
	started = time.Now()
	if _, ok := LineMap(old, shuffled); ok || time.Since(started) > diffTimeout/2 {
		t.Fatalf("asked again: %v after %s", ok, time.Since(started))
	}
}

func TestTheLineMapsKeptHaveABound(t *testing.T) {
	cache := mapCache{entries: map[mapKey]*list.Element{}, order: list.New()}
	for i := range 3 * mapsKept {
		cache.put(mapKey{previous: [2]uint64{uint64(i)}}, mapFound{make(Mapping, mapRunsKept/10), true})
	}
	if len(cache.entries) != 10 || cache.runs != mapRunsKept || cache.order.Len() != 10 {
		t.Fatalf("%d maps of %d runs", len(cache.entries), cache.runs)
	}
	for i := range 3 * mapsKept {
		cache.put(mapKey{current: [2]uint64{uint64(i)}}, mapFound{})
	}
	if len(cache.entries) != mapsKept || cache.runs != 0 {
		t.Fatalf("%d maps of %d runs", len(cache.entries), cache.runs)
	}
}
