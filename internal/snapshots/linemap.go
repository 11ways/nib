package snapshots

import (
	"container/list"
	"hash/maphash"
	"slices"
	"sync"
	"time"

	"github.com/11ways/nib/internal/diff"
)

// diffTimeout bounds one diff of two versions of a file.
const diffTimeout = time.Second

// rewritten is how many lines of two texts may be on one side only before their map leaves those lines out of the diff: its time grows with
// the square of the lines changed, so two versions of a file rewritten whole would take all of diffTimeout and tell nothing.
const rewritten = 500

// LineChanges is the line diff from previous to current; ok is false when it times out.
func LineChanges(previous, current []string) ([]diff.Change, bool) {
	return diff.Arrays(previous, current, diffTimeout)
}

// mapped is count lines from before on in one text that are the lines from after on in another.
type mapped struct{ before, after, count int }

// Mapping is which line of one text each line of an earlier one still is, as runs in the order of both; the lines that changed or went are
// in none.
type Mapping []mapped

// At is the later number of line; ok is false when the line is there no more.
func (m Mapping) At(line int) (now int, ok bool) {
	i, _ := slices.BinarySearchFunc(m, line, func(r mapped, line int) int { return r.before + r.count - 1 - line })
	if i < len(m) && m[i].before <= line {
		return line - m[i].before + m[i].after, true
	}
	return 0, false
}

// Back is the mapping from the later text to the earlier one.
func (m Mapping) Back() Mapping {
	back := make(Mapping, len(m))
	for i, r := range m {
		back[i] = mapped{r.after, r.before, r.count}
	}
	return back
}

// add maps one more pair of lines, both after every pair before.
func (m Mapping) add(before, after int) Mapping {
	if n := len(m); n > 0 && m[n-1].before+m[n-1].count == before && m[n-1].after+m[n-1].count == after {
		m[n-1].count++
		return m
	}
	return append(m, mapped{before, after, 1})
}

// LineMap maps 1-based previous line numbers to current ones across unchanged runs; ok is false when the diff times out. What it found for
// two texts is kept for a while, that included, since one read of a file asks for the same few several times.
func LineMap(previous, current []string) (Mapping, bool) {
	key := mapKey{textKey(previous), textKey(current)}
	if found, ok := lineMaps.get(key); ok {
		return found.mapping, found.ok
	}
	mapping, ok := lineMap(previous, current)
	lineMaps.put(key, mapFound{mapping, ok})
	return mapping, ok
}

func lineMap(previous, current []string) (Mapping, bool) {
	before, after := shared(previous, current), shared(current, previous)
	if len(previous)-len(before)+len(current)-len(after) <= rewritten {
		changes, ok := LineChanges(previous, current)
		if !ok {
			return nil, false
		}
		return follow(changes, func(i int) int { return i + 1 }, func(i int) int { return i + 1 }), true
	}
	// A line the other text lacks is in no diff's unchanged runs, so what is left maps as well without it.
	pick := func(lines []string, at []int) []string {
		picked := make([]string, len(at))
		for i, line := range at {
			picked[i] = lines[line-1]
		}
		return picked
	}
	changes, ok := LineChanges(pick(previous, before), pick(current, after))
	if !ok {
		return nil, false
	}
	return follow(changes, func(i int) int { return before[i] }, func(i int) int { return after[i] }), true
}

// shared are the numbers of lines that other holds too, anywhere.
func shared(lines, other []string) []int {
	held := make(map[string]bool, len(other))
	for _, line := range other {
		held[line] = true
	}
	found := make([]int, 0, len(lines))
	for i, line := range lines {
		if held[line] {
			found = append(found, i+1)
		}
	}
	return found
}

// follow is the mapping the unchanged runs of changes make; before and after number the lines the diff was given, counted from 0.
func follow(changes []diff.Change, before, after func(i int) int) Mapping {
	var mapping Mapping
	b, a := 0, 0
	for _, change := range changes {
		switch {
		case change.Added:
			a += change.Count
		case change.Removed:
			b += change.Count
		default:
			for range change.Count {
				mapping = mapping.add(before(b), after(a))
				b++
				a++
			}
		}
	}
	return mapping
}

// lineMaps are the mappings found last: at most mapsKept, of mapRunsKept runs in all, each kept by hashes of its texts, never the texts.
var lineMaps = mapCache{entries: map[mapKey]*list.Element{}, order: list.New()}

const (
	mapsKept    = 64
	mapRunsKept = 200_000
)

type (
	mapKey   struct{ previous, current [2]uint64 }
	mapFound struct {
		mapping Mapping
		ok      bool
	}
	mapEntry struct {
		key   mapKey
		found mapFound
	}
	mapCache struct {
		mu      sync.Mutex
		entries map[mapKey]*list.Element
		order   *list.List
		runs    int
	}
)

var seeds = [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}

// textKey is 128 bits of hash, under seeds of this process, that stand for a text's lines.
func textKey(lines []string) (key [2]uint64) {
	for i, seed := range seeds {
		var h maphash.Hash
		h.SetSeed(seed)
		for _, line := range lines {
			h.WriteString(line)
			h.WriteByte('\n')
		}
		key[i] = h.Sum64()
	}
	return key
}

func (c *mapCache) get(key mapKey) (mapFound, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return mapFound{}, false
	}
	c.order.MoveToBack(element)
	return element.Value.(mapEntry).found, true
}

func (c *mapCache) put(key mapKey, found mapFound) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		return
	}
	c.entries[key] = c.order.PushBack(mapEntry{key, found})
	c.runs += len(found.mapping)
	for len(c.entries) > mapsKept || c.runs > mapRunsKept {
		oldest := c.order.Remove(c.order.Front()).(mapEntry)
		delete(c.entries, oldest.key)
		c.runs -= len(oldest.found.mapping)
	}
}
