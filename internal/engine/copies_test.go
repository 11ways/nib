package engine

import (
	"fmt"
	"strings"
	"testing"
)

const twoFunctions = "package a\n\nfunc one() {\n\treturn\n}\n\nfunc two() {\n\tone()\n\tone()\n}\n"

func TestLinesAreCopiedFromAnotherFileAndMovedWithACut(t *testing.T) {
	f := newFixture(t)
	f.put("a.go", twoFunctions)
	f.put("b.go", "package a\n\n// The rest.\n")
	_, a := f.read("a.go:1-")
	_, b := f.read("b.go")
	result, err := f.engine.Patch(f.ctx, fmt.Sprintf("[b.go#%s]\nPUT <3:\nFROM", b))
	if err == nil {
		t.Fatal(result.Text)
	}
	result, err = f.engine.Patch(f.ctx, fmt.Sprintf("[b.go#%s]\nPUT <3: FROM a.go#%s 7.=10\nPUT >$:\n+// End.\n[a.go#%[2]s]\nCUT 6.=10", b, a))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := f.get("b.go"), "package a\n\nfunc two() {\n\tone()\n\tone()\n}\n// The rest.\n// End.\n"; got != want {
		t.Fatalf("b.go holds %q, want %q", got, want)
	}
	if got, want := f.get("a.go"), "package a\n\nfunc one() {\n\treturn\n}\n"; got != want {
		t.Fatalf("a.go holds %q, want %q", got, want)
	}
	if !strings.Contains(result.Text, "[lines 3-6 copied from a.go:7-10]\n7:// The rest.") || strings.Contains(result.Text, "Warnings") {
		t.Fatal(result.Text)
	}
	// The agent holds the lines it copied, so it may edit them right away.
	if _, err := f.engine.Patch(f.ctx, fmt.Sprintf("[b.go#%s]\nPUT 4:\n+\ttwice()", f.tag(result.Text))); err != nil {
		t.Fatal(err)
	}
}

func TestLinesAreCopiedWithinAFileInAnyForm(t *testing.T) {
	const content = "a\nb\nc\nd\ne\n"
	for hunk, want := range map[string]string{
		"PUT >4: FROM a.txt#%s 1.=2":           "a\nb\nc\nd\na\nb\ne\n",
		"PUT <1: FROM a.txt#%s 5":              "e\na\nb\nc\nd\ne\n",
		"PUT 2.=3: FROM a.txt#%s 3.=5":         "a\nc\nd\ne\nd\ne\n",
		"PUT 2: FROM a.txt#%s 4,1.=2":          "a\nd\na\nb\nc\nd\ne\n",
		"PUT >$: FROM a.txt#%s 1":              "a\nb\nc\nd\ne\na\n",
		"PUT 2:\n~b\nFROM a.txt#%s 4":          "",
		"PUT 2: FROM a.txt#%s 4\n~b":           "a\nd\nc\nd\ne\n",
		"PUT 2: FROM a.txt#%s 4\n-b":           "a\nd\nc\nd\ne\n",
		"PUT >3: FROM [a.txt#%s] 1.=2":         "a\nb\nc\na\nb\nd\ne\n",
		"CUT 1.=2\nPUT >4: FROM a.txt#%s 1.=2": "c\nd\na\nb\ne\n",
	} {
		f := newFixture(t)
		f.put("a.txt", content)
		_, tag := f.read("a.txt")
		result, err := f.engine.Patch(f.ctx, "["+"a.txt#"+tag+"]\n"+fmt.Sprintf(hunk, tag))
		if want == "" {
			if err == nil {
				t.Errorf("%s applied", hunk)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", hunk, err)
			continue
		}
		if got := f.get("a.txt"); got != want {
			t.Errorf("%s: %q, want %q\n%s", hunk, got, want, result.Text)
		}
	}
	// Without a file the lines are this one's, and a whole block goes by its first line.
	f := newFixture(t)
	f.put("a.go", twoFunctions)
	f.edit("a.go", "PUT <3: FROM 7*\nCUT 6.=10")
	if got, want := f.get("a.go"), "package a\n\nfunc two() {\n\tone()\n\tone()\n}\nfunc one() {\n\treturn\n}\n"; got != want {
		t.Fatalf("a.go holds %q, want %q", got, want)
	}
}

func TestCopiedLinesAreAnchorsLikeAnyOther(t *testing.T) {
	f := newFixture(t)
	var content strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&content, "line number %d\n", i)
	}
	f.put("from.txt", content.String())
	f.put("to.txt", "top\r\nend\r\n")
	_, to := f.read("to.txt")
	_, from := f.read("from.txt:1-3")
	patch := fmt.Sprintf("[to.txt#%s]\nPUT >1: FROM from.txt#%s 3.=5", to, from)
	// Lines never seen are shown first, and the same patch then goes through.
	refusal := f.refused(patch)
	if !strings.Contains(refusal, "anchors to lines 4-5 of from.txt") || !strings.Contains(refusal, "*4:line number 4\n*5:line number 5") {
		t.Fatal(refusal)
	}
	if got := f.get("to.txt"); got != "top\r\nend\r\n" {
		t.Fatalf("a refused patch wrote %q", got)
	}
	if _, err := f.engine.Patch(f.ctx, patch); err != nil {
		t.Fatal(err)
	}
	if got, want := f.get("to.txt"), "top\r\nline number 3\r\nline number 4\r\nline number 5\r\nend\r\n"; got != want {
		t.Fatalf("to.txt holds %q, want %q", got, want)
	}
	_, to = f.read("to.txt")
	for hunk, message := range map[string]string{
		"PUT >1: FROM from.txt#0000 1.=2":           "tag #0000 was not issued for this file in this session",
		"PUT >1: FROM from.txt#" + from + " 29.=31": "Line 31 does not exist in from.txt (file has 30 lines)",
		"PUT >1: FROM gone.txt#" + from + " 1":      "gone.txt does not exist",
		"PUT >1: FROM from.txt#" + to + " 1":        "Tag #" + to + " was issued for",
	} {
		if refusal := f.refused("[to.txt#" + to + "]\n" + hunk); !strings.Contains(refusal, message) {
			t.Errorf("%s: %s", hunk, refusal)
		}
	}
	// Lines that moved since the tag are followed, with a note; lines that changed are refused.
	f.put("from.txt", "new first line\n"+strings.Replace(content.String(), "line number 5\n", "line number five\n", 1))
	result, err := f.engine.Patch(f.ctx, fmt.Sprintf("[to.txt#%s]\nPUT 1: FROM from.txt#%s 2.=3", to, from))
	if err != nil || !strings.Contains(result.Text, "the file changed since that tag, and the lines named are now 3-4 of [from.txt#") {
		t.Fatalf("%v %s", err, result.Text)
	}
	if got := f.get("to.txt"); !strings.HasPrefix(got, "line number 2\r\nline number 3\r\nline number 3\r\n") {
		t.Fatalf("to.txt holds %q", got)
	}
	if refusal := f.refused(fmt.Sprintf("[to.txt#%s]\nPUT 1: FROM from.txt#%s 4.=5", f.tag(result.Text), from)); !strings.Contains(refusal, "file changed between read and edit") {
		t.Fatal(refusal)
	}
}

// An agent given a tag by another holds none of the file's lines, so those it copies by it are not lines it has seen.
func TestLinesCopiedUnseenStayUnseen(t *testing.T) {
	f := newFixture(t)
	f.put("from.txt", "one\ntwo\nthree\n")
	f.put("to.txt", "top\n")
	_, from := f.read("from.txt")
	other := *f.ctx
	other.Session = "t"
	result, err := f.engine.Read(&other, ReadArgs{Paths: []string{"to.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	result, err = f.engine.Patch(&other, fmt.Sprintf("[to.txt#%s]\nPUT >1: FROM from.txt#%s 2.=3", f.tag(result.Text), from))
	if err != nil || !strings.Contains(result.Text, "[lines 2-3 copied from from.txt:2-3]") {
		t.Fatalf("%v %s", err, result.Text)
	}
	if _, err := f.engine.Patch(&other, fmt.Sprintf("[to.txt#%s]\nPUT 3:\n+x", f.tag(result.Text))); err == nil || !strings.Contains(err.Error(), "never displayed") {
		t.Fatalf("an edit of a line copied unseen: %v", err)
	}
}

func TestTheSandboxHoldsForCopiedLines(t *testing.T) {
	f, outside := newFixture(t), newFixture(t)
	outside.put("secret.txt", "secret\n")
	f.put("a.txt", "a\n")
	_, tag := f.read("a.txt")
	f.ctx.Sandbox = true
	if refusal := f.refused(fmt.Sprintf("[a.txt#%s]\nPUT >1: FROM %s#0000 1", tag, outside.path("secret.txt"))); !strings.Contains(refusal, "outside the sandbox") || strings.Contains(refusal, ":secret") {
		t.Fatal(refusal)
	}
}
