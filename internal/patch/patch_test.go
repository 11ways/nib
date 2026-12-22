package patch

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/snapshots"
)

// shape renders sections the way the TypeScript parser's JSON did, tail edges at -1.
func shape(sections []*Section) []any {
	var out []any
	for _, s := range sections {
		if s.Create {
			out = append(out, map[string]any{"kind": "create", "path": s.Path, "content": s.Content, "line": float64(s.Line)})
			continue
		}
		section := map[string]any{"kind": "edit", "path": s.Path, "line": float64(s.Line)}
		if s.Tag != nil {
			section["tag"] = *s.Tag
		}
		if s.Remove {
			section["remove"] = true
		}
		if s.Move != "" {
			section["move"] = s.Move
		}
		if s.Copy != "" {
			section["copy"] = s.Copy
		}
		edits := []any{}
		for _, e := range s.Edits {
			edit := map[string]any{"start": float64(e.Start), "end": float64(e.End), "operation": [...]string{"replace", "before", "after"}[e.Operation], "content": toAny(e.Content)}
			if e.Edge {
				edit["start"], edit["end"], edit["edge"] = float64(-1), float64(-1), "tail"
			}
			if e.Block {
				edit["block"] = true
			}
			if e.HasChecks {
				edit["checks"] = toAny(e.Checks)
			}
			if e.Sub != nil {
				edit["sub"] = *e.Sub
			}
			if len(e.Old) > 0 {
				edit["old"] = toAny(e.Old)
			}
			if e.Written != "" {
				edit["written"] = e.Written
			}
			if e.Import != "" {
				edit["import"] = e.Import
			}
			edits = append(edits, edit)
		}
		section["edits"] = edits
		out = append(out, section)
	}
	return out
}

func toAny(lines []string) []any {
	out := []any{}
	for _, line := range lines {
		out = append(out, line)
	}
	return out
}

// testdata/corpus.json holds patches with what nib's parser returns for them, or its error message; it began as the TypeScript parser's
// answers, which nib's language has grown past.
func TestParseMatchesCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input    string
		Sections []any
		Error    *string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		sections, err := Parse(c.Input)
		if c.Error != nil {
			if err == nil || err.Error() != *c.Error {
				t.Errorf("Parse(%q) error = %v, want %q", c.Input, err, *c.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("Parse(%q) failed: %v", c.Input, err)
			continue
		}
		if got := shape(sections); !reflect.DeepEqual(got, c.Sections) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(c.Sections)
			t.Errorf("Parse(%q)\n got %s\nwant %s", c.Input, gotJSON, wantJSON)
		}
	}
}

func TestImportTakesNamesAndNeedsNoTag(t *testing.T) {
	sections, err := Parse("[A.java]\nIMPORT java.util.List, static org.junit.Assert.assertEquals\n[B.java#ABCD]\nPUT 2:\n+x\nIMPORT a.B")
	if err != nil {
		t.Fatal(err)
	}
	got := shape(sections)
	want := []any{
		map[string]any{"kind": "edit", "path": "A.java", "line": float64(1), "edits": []any{
			map[string]any{"start": float64(-1), "end": float64(-1), "edge": "tail", "operation": "after", "content": []any{}, "import": "java.util.List"},
			map[string]any{"start": float64(-1), "end": float64(-1), "edge": "tail", "operation": "after", "content": []any{}, "import": "static org.junit.Assert.assertEquals"},
		}},
		map[string]any{"kind": "edit", "path": "B.java", "tag": "ABCD", "line": float64(3), "edits": []any{
			map[string]any{"start": float64(2), "end": float64(2), "operation": "replace", "content": []any{"x"}},
			map[string]any{"start": float64(-1), "end": float64(-1), "edge": "tail", "operation": "after", "content": []any{}, "import": "a.B"},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		t.Fatalf("got %s", gotJSON)
	}
	for input, message := range map[string]string{
		"[A.java]\nIMPORT a.B\n+import a.B;": "IMPORT takes no + - or ~ rows",
		"[A.java]\nIMPORT a.B,,c.D":          "IMPORT takes names with commas between them",
	} {
		if _, err := Parse(input); err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("%q: %v", input, err)
		}
	}
}

func TestALineNumberNoFileHasIsRefused(t *testing.T) {
	for _, line := range []string{"PUT 99999999999999999999:", "PUT 1.=1073741825:", "PUT 3:=99999999999999999999:", "PUT >99999999999999999999:", "PUT >99999999999999999999*:", "CUT 1.=99999999999999", "CUT 99999999999999*", "SUB 99999999999999: x"} {
		sections, err := Parse("[a.go#ABCD]\n" + line + "\n+x\n[b.go#ABCD]\nCUT 1")
		if err == nil || !strings.HasPrefix(err.Error(), "Patch line 2: no file nib edits has a line ") {
			t.Errorf("%s: %v", line, err)
		}
		if len(sections) != 2 || sections[0].Broken == "" || sections[1].Broken != "" {
			t.Errorf("%s: the other section must stay sound", line)
		}
	}
}

func TestAPutNamesTheLinesItCopies(t *testing.T) {
	sections, err := Parse("[a.go#ABCD]\nPUT >4: FROM src/my file.go#3c4d 10.=60\n~four\nPUT 7.=8: FROM 1,3.=5,9*\n[b.go]\nPUT >$: FROM \"a.go#x\"#0123 2")
	if err != nil {
		t.Fatal(err)
	}
	want := []snapshots.Copied{
		{Path: "src/my file.go", Tag: "3C4D", Ranges: []snapshots.Range{{Start: 10, End: 60}}},
		{Ranges: []snapshots.Range{{Start: 1, End: 1}, {Start: 3, End: 5}, {Start: 9, End: 9, Block: true}}},
		{Path: "a.go#x", Tag: "0123", Ranges: []snapshots.Range{{Start: 2, End: 2}}},
	}
	edits := append(sections[0].Edits, sections[1].Edits...)
	for i, e := range edits {
		if e.From == nil || !reflect.DeepEqual(*e.From, want[i]) || len(e.Content) != 0 {
			t.Errorf("hunk %d: %+v", i+1, e.From)
		}
	}
	if e := edits[0]; e.Start != 4 || e.Operation != snapshots.After || !e.HasChecks {
		t.Errorf("%+v", e)
	}
	for hunk, message := range map[string]string{
		"PUT >4: FROM":                      "FROM names a file with its tag and lines of it",
		"PUT >4: FROM b.go 1.=2":            "FROM names a file with its tag and lines of it",
		"PUT >4: FROM b.go#ABCD":            "FROM names a file with its tag and lines of it",
		"PUT >4: FROM b.go#ABCD 1-2":        "FROM names a file with its tag and lines of it",
		"PUT >4: FROM b.go#ABCD 5.=2":       "range 5.=2 is reversed",
		"PUT >4: FROM b.go#ABCD 1.=2\n+row": "a PUT with FROM takes no + rows",
		"CUT 4: FROM b.go#ABCD 1":           "expected PUT N.=M:",
	} {
		if _, err := Parse("[a.go#ABCD]\n" + hunk); err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("%q: %v", hunk, err)
		}
	}
	if _, err := Parse("[a.go]\nPUT >$: FROM 1.=2"); err == nil || !strings.Contains(err.Error(), "FROM without a file copies from this section's own") {
		t.Error(err)
	}
}
