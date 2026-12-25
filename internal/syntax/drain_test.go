package syntax

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestDrainLetsGoOfWhatParsesPooled(t *testing.T) {
	var source strings.Builder
	source.WriteString("package p\n")
	for i := range 700 {
		fmt.Fprintf(&source, "func f%d(a, b int) int { if a > b { return a*%d + g(b, a) }; return b }\n", i, i)
	}
	live := func() uint64 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	parses := func() {
		t.Helper()
		if found, err := Find(context.Background(), "p.go", []byte(source.String()), "f699"); err != nil || len(found) != 1 {
			t.Fatal(found, err)
		}
	}
	parses()
	Drain()
	drained := live()
	parses()
	if pooled := live(); pooled < drained+2<<20 {
		t.Skipf("the parser pools only %d KB now", (int64(pooled)-int64(drained))>>10)
	}
	Drain()
	if left := live(); left > drained+1<<20 {
		t.Errorf("%d KB more than before the parse", (left-drained)>>10)
	}
}
