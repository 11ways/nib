package engine

import (
	"strings"
	"testing"
	"time"
)

func TestAFileTheParserCannotFinishIsStillReadAndEdited(t *testing.T) {
	f := newFixture(t)
	table := "static const unsigned char b[] = {\n" + strings.Repeat("  0x89, 0x50, 0x4e, 0x47,\n", 400) + "};\n\nint get(int i) {\n  return b[i];\n}\n"
	f.put("a.c", table)
	started := time.Now()
	result, err := f.engine.Read(f.ctx, ReadArgs{Paths: []string{"a.c:get"}})
	if err != nil || !strings.Contains(result.Text, "the C parser did not finish this file in") || !strings.Contains(result.Text, "grep get instead") {
		t.Fatalf("%v %s", err, result.Text)
	}
	first := f.edit("a.c", "PUT 405:\n+  return b[i + 1];")
	if !strings.Contains(first, "Edits to this file get no syntax or import checks: the C parser did not finish this file in") {
		t.Fatal(first)
	}
	if second := f.edit("a.c", "PUT 405:\n+  return b[i + 2];"); strings.Contains(second, "Warnings") {
		t.Fatal(second)
	}
	_, tag := f.read("a.c:1-")
	if refusal := f.refused("[a.c#" + tag + "]\nCUT 404*"); !strings.Contains(refusal, "the C parser did not finish this file in") || !strings.Contains(refusal, "use PUT N.=M: or CUT N.=M instead") {
		t.Fatal(refusal)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("took %s", took)
	}
}
