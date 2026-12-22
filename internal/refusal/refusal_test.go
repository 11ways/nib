package refusal

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAReasonKeepsOnlyNibsOwnWords(t *testing.T) {
	for message, want := range map[string]string{
		"Line 12 does not exist in src/secret/plan.go (file has 9 lines)":                              "Line ... does not exist in ... (file has ... lines)",
		"~repo/a.go already exists; pass the tag from its latest read to overwrite it, or use edit":    "... already exists; pass the tag from its latest read to overwrite it, or use edit",
		"Notes.md has no heading that begins with \"Launch in the spring\", and none of that level":    "... has no heading that begins with ... and none of that level",
		"Edits overlap at 4: two hunks insert at the same place\n\n[a.go#1A2B]\n4:the words of a file": "Edits overlap at ... two hunks insert at the same place",
		"write takes no hunter2 (`the file` path), so nothing was written":                             "write takes no ... path), so nothing was written",
	} {
		if got := Reason(message); got != want {
			t.Errorf("%q\n got %q\nwant %q", message, got, want)
		}
	}
	if got := Reason(strings.Repeat("the file ", 100)); len(strings.Fields(got)) != reasonWords {
		t.Errorf("a long message keeps %d words", len(strings.Fields(got)))
	}
}

func TestAFormKeepsTheShapeOfACallAndNoneOfItsText(t *testing.T) {
	patch := "[~repo/secret.go#1A2B]\nPUT 12.=15:\n+password\nSUB 3: old secret\n+x\nCUT 7\nPUT 20.=21:\n-old text\nPUT >30*:\n+y\n~check\nsome context\n[b.go]\nREM\n*** Add File: c.go"
	encoded, _ := json.Marshal(map[string]any{"input": patch})
	for call, want := range map[string]string{
		`{"paths":["a/plan.go:10-20","b.go:5+3","c.go#1A2B","d.go@HEAD~2:4","e.go:Type.member","n.md:## Launch","f@2x.png","g.go"],"plain":true}`: "paths[path:N-N, path:N+N, path#TAG, path@REV:N, path:NAME, path@REV, path] plain=true",
		`{"paths":"a.go:100:200"}`:                                      "paths[path:N:N]",
		`{"pattern":"secret","glob":"*.go","before":3,"mode":"files"}`:  "before glob mode pattern",
		`{"path":"a.txt","content":"secret","tag":"1A2B"}`:              "content path[path] tag",
		`{"command":"curl secret","a secret name":1,"dry_run":"later"}`: "... command dry_run",
		string(encoded): "input[[path#TAG], PUT N.=N, SUB N, CUT N, - row, PUT >N*, ~TEXT, other row, ...]",
		`["a.go"]`:      "no object",
	} {
		if got := Form(json.RawMessage(call)); got != want {
			t.Errorf("%s\n got %q\nwant %q", call, got, want)
		}
	}
}

func TestWhatACallChangedIsNamedByItsPart(t *testing.T) {
	patch := func(text string) json.RawMessage {
		encoded, _ := json.Marshal(map[string]any{"input": text})
		return encoded
	}
	first := patch("[a.go#1A2B]\nPUT 12.=15:\n+x")
	for _, tc := range []struct {
		after json.RawMessage
		want  []string
	}{
		{first, nil},
		{patch("[a.go#3C4D]\nPUT 12.=15:\n+x"), []string{"tags"}},
		{patch("[a.go#3C4D]\nPUT 13.=16:\n+x"), []string{"tags", "lines"}},
		{patch("[a.go#1A2B]\nPUT 12.=15:\n+y"), []string{"text"}},
		{patch("[b.go#1A2B]\nPUT 12.=15:\n+x"), []string{"files"}},
		{patch("[a.go#1A2B]\nCUT 12.=15\n+x"), []string{"text"}},
	} {
		if got := Changed(first, tc.after); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.after, got, tc.want)
		}
	}
	if got := Changed(json.RawMessage(`{"paths":["a"],"full":true}`), json.RawMessage(`{"paths":["b"],"full":true,"my secret":1}`)); !slices.Equal(got, []string{"...", "paths"}) {
		t.Errorf("arguments: %v", got)
	}
}

func TestTheLogIsTheStateFoldersUnlessNamedOrOff(t *testing.T) {
	getenv := func(value string) func(string) string {
		return func(name string) string {
			return map[string]string{"XDG_STATE_HOME": "/s", "NIB_REFUSAL_LOG": value}[name]
		}
	}
	if got := Default(getenv("")); got != filepath.Join("/s", "nib", File) {
		t.Errorf("default %q", got)
	}
	if got := Default(getenv("off")); got != "" {
		t.Errorf("off %q", got)
	}
	path := filepath.Join(t.TempDir(), "state", File)
	Record(path, []Event{{Time: time.Unix(1, 0).UTC(), Tool: "edit", Reason: "r", Form: "input", Next: Served, Changed: []string{"lines"}}})
	if events, err := Read(path); err != nil || len(events) != 1 || events[0].Changed[0] != "lines" || events[0].Next != Served {
		t.Fatalf("%+v %v", events, err)
	}
}
