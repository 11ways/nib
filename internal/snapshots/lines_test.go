package snapshots

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

// moments is a set as a map, the plain model runs are checked against.
func moments(l Lines) map[int]int64 {
	out := map[int]int64{}
	for line, at := range l.All() {
		out[line] = at
	}
	return out
}

func sound(l Lines) error {
	for i, r := range l {
		if r.From > r.To || i > 0 && r.From <= l[i-1].To {
			return fmt.Errorf("run %d of %v", i, l)
		}
		if i > 0 && r.From == l[i-1].To+1 && r.At == l[i-1].At {
			return fmt.Errorf("runs %d and %d of %v are one", i-1, i, l)
		}
	}
	return nil
}

func TestLinesAnswerAsAMapOfMomentsWould(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		var set Lines
		model := map[int]int64{}
		for now := range int64(random.IntN(8)) {
			lines := make([]int, random.IntN(12))
			for i := range lines {
				lines[i] = 1 + random.IntN(20)
				if i > 0 && random.IntN(3) > 0 {
					lines[i] = lines[i-1] + 1
				}
				if _, ok := model[lines[i]]; !ok {
					model[lines[i]] = now
				}
			}
			held, copied := set, moments(set)
			set = set.with(lines, now)
			if !reflect.DeepEqual(moments(held), copied) {
				t.Fatalf("adding to a set changed it: %v, was %v", held, copied)
			}
		}
		if err := sound(set); err != nil || !reflect.DeepEqual(moments(set), model) {
			t.Fatalf("%v: %v, want %v", err, set, model)
		}
		moment, length := int64(random.IntN(8)), random.IntN(24)
		other := Lines{}.with([]int{1 + random.IntN(20), 1 + random.IntN(20)}, moment)
		both := union(set, other)
		if err := sound(both); err != nil {
			t.Fatal(err)
		}
		for line := range 40 {
			at, ok := model[line]
			if got, has := set.At(line); has != ok || got != at || set.Has(line) != ok {
				t.Fatalf("line %d of %v", line, set)
			}
			if set.before(moment).Has(line) != (ok && at < moment) || set.after(moment).Has(line) != (ok && at >= moment) || set.within(length).Has(line) != (ok && line <= length) {
				t.Fatalf("line %d of %v at %d and length %d", line, set, moment, length)
			}
			want := int64(math.MaxInt64)
			for _, l := range []Lines{set, other} {
				if at, ok := l.At(line); ok {
					want = min(want, at)
				}
			}
			if got, ok := both.At(line); ok != (want != math.MaxInt64) || ok && got != want {
				t.Fatalf("line %d of %v and %v is %d", line, set, other, got)
			}
		}
		data, err := json.Marshal(set)
		var read Lines
		if err != nil || json.Unmarshal(data, &read) != nil || !reflect.DeepEqual(moments(read), model) {
			t.Fatalf("%s: %v", data, err)
		}
	}
	if Lines(nil).with([]int{}, 1) == nil || Lines(nil).before(1) != nil || Lines(nil).Has(0) {
		t.Fatal("an empty set restricts, and no set does not")
	}
	for _, bad := range []string{`[[2,1,0]]`, `[[1,3,0],[3,4,0]]`, `[[0,1,0]]`, `{"1":5}`} {
		if json.Unmarshal([]byte(bad), &Lines{}) == nil {
			t.Fatalf("%s was taken", bad)
		}
	}
}

// Many agents that each read the same large files whole hold one text and one run each, and scattered lines count toward the limit.
func TestSeenLinesCostTheirRunsAndCountTowardTheLimit(t *testing.T) {
	const files, agents, length = 10, 40, 5000
	whole := make([]int, length)
	for i := range whole {
		whole[i] = i + 1
	}
	heap := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	store := NewStore()
	body := make([]View, files)
	for i := range body {
		text := make([]string, length)
		for j := range text {
			text[j] = fmt.Sprintf("file %d line %d", i, j)
		}
		body[i] = lines(text...)
	}
	before := heap()
	for agent := range agents {
		for i, v := range body {
			store.Record(fmt.Sprint(agent), fmt.Sprint(i), v, whole, whole)
		}
	}
	if grown := int64(heap()) - int64(before); grown > 4<<20 {
		t.Fatalf("%d MB for %d records of one run each", grown>>20, files*agents)
	}
	runtime.KeepAlive(store)

	scattered := make([]int, 0, length/2)
	for line := 1; line <= length; line += 2 {
		scattered = append(scattered, line)
	}
	small := NewStoreWith(Limits{Paths: 1000, Versions: 4, Units: 2*len(body[0].Key) + 3*runUnits*len(scattered)})
	for agent := range 10 {
		small.Record(fmt.Sprint(agent), "f", body[0], scattered, nil)
	}
	if held := len(small.histories); held != 2 {
		t.Fatalf("%d histories of %d runs fit a limit of about 3", held, len(scattered))
	}
	small.Forget("9", time.Now().Add(time.Hour))
	small.Copy("8", "9", time.Time{})
	small.Copy("none", "8", time.Time{})
	small.Copy("none", "9", time.Time{})
	if small.units != 0 || len(small.texts) != 0 {
		t.Fatalf("an empty store counts %d units and %d texts", small.units, len(small.texts))
	}
}

// A version handed out is read without the lock while another call records the same file.
func TestAHeldVersionIsSafeBesideRecords(t *testing.T) {
	store := NewStore()
	text := lines("a", "b", "c")
	store.Record("s", "/f", text, []int{1}, nil)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 300 {
				store.Record("s", "/f", text, []int{1 + i%3}, []int{1 + i%3})
				store.Forget("s", time.Now())
			}
		})
		wg.Go(func() {
			for range 300 {
				for _, v := range store.Versions("s", "/f") {
					_, _, _, _ = v.Seen.Has(2), v.Known.Has(2), v.Lines, v.Key
				}
				store.Held("s", "/f", text)
			}
		})
	}
	wg.Wait()
}
