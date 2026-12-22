package engine

import (
	"fmt"
	"strings"
	"testing"
)

func TestATagFromBeforeARunOfEditsIsNoInventedOne(t *testing.T) {
	f := newFixture(t)
	var content strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&content, "line number %d\n", i)
	}
	f.put("a.txt", content.String())
	_, first := f.read("a.txt")
	tag := first
	change := func(n int) {
		t.Helper()
		result, err := f.engine.Patch(f.ctx, fmt.Sprintf("[a.txt#%s]\nPUT 1:\n+first line, change %d\n+and one more", tag, n))
		if err != nil {
			t.Fatal(err)
		}
		tag = f.tag(result.Text)
	}
	for n := range 10 {
		change(n)
	}
	// Ten edits later the first read's numbers still say which line is meant.
	result, err := f.engine.Patch(f.ctx, "[a.txt#"+first+"]\nPUT 30:\n+line THIRTY")
	if err != nil || !strings.Contains(result.Text, "Recovered") {
		t.Fatalf("%v %s", err, result.Text)
	}
	if got := f.get("a.txt"); !strings.Contains(got, "line number 29\nline THIRTY\nline number 31\n") {
		t.Fatal(got)
	}
	tag = f.tag(result.Text)
	for n := range 20 {
		change(10 + n)
	}
	refusal := f.refused("[a.txt#" + first + "]\nPUT 31:\n+line THIRTY-ONE")
	if !strings.Contains(refusal, "tag #"+first+" is of an older version of this file than nib keeps") || strings.Contains(refusal, "invent") || !strings.Contains(refusal, "*31:") {
		t.Fatal(refusal)
	}
	if result, err := f.engine.Patch(f.ctx, "[a.txt#"+first+"]\nPUT >$:\n+the end"); err != nil || !strings.Contains(result.Text, "Tag #"+first+" is of an older version of this file than nib keeps. The edit was applied only because") {
		t.Fatalf("%v %s", err, result.Text)
	}
	if refusal := f.refused("[a.txt#0000]\nPUT 31:\n+x"); !strings.Contains(refusal, "never invent tags") {
		t.Fatal(refusal)
	}
}
