package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestArgumentsUnderAnotherNameAreReadWhenTheyCanMeanOneThing(t *testing.T) {
	for _, tc := range []struct{ tool, sent, read, note string }{
		{"read", `{"path":"a.txt"}`, `{"paths":["a.txt"]}`, `[read takes paths, like ["a.txt"]; path was read that way]`},
		{"read", `{"path":["a.txt","b.txt"]}`, `{"paths":["a.txt","b.txt"]}`, `[read takes paths, like ["a.txt","b.txt"]; path was read that way]`},
		{"read", `{"paths":["a.txt"],"limit":2,"offset":10}`, `{"paths":["a.txt:10+2"]}`, `[read takes paths, like ["a.txt:10+2"]; offset, limit were read that way]`},
		{"read", `{"paths":"a.txt","start_line":10,"end_line":"12"}`, `{"paths":["a.txt:10-12"]}`, `[read takes paths, like ["a.txt:10-12"]; start_line, end_line were read that way]`},
		{"read", `{"paths":"a.txt","limit":5}`, `{"paths":["a.txt:1+5"]}`, `[read takes paths, like ["a.txt:1+5"]; limit was read that way]`},
		{"read", `{"paths":["a.txt","b.txt"],"offset":0,"limit":0}`, `{"paths":["a.txt","b.txt"]}`, `[read takes paths, like ["a.txt","b.txt"]; offset, limit were read that way]`},
		{"read", `{"paths":"a.txt","max_line_length":9}`, `{"maxLineLength":9,"paths":"a.txt"}`, `[max_line_length was read as maxLineLength, nib's name for it]`},
		{"read", `{"paths":"a.txt","path":["a.txt"]}`, `{"paths":["a.txt"]}`, `[read takes paths, like ["a.txt"]; path was read that way]`},
		{"read", `{"paths":"a.txt","path":"","offset":null}`, `{"paths":"a.txt"}`, `[path was empty, so left out]`},
		{"skim", `{"path":"run.log","offset":-3,"expect":"x"}`, "", "offset must be at least 0"},
		{"grep", `{"pattern":"x","context":3}`, `{"after":3,"before":3,"pattern":"x"}`, `[context was read as before and after, nib's name for it]`},
		{"grep", `{"pattern":"x","-C":3,"-A":5}`, `{"after":5,"before":3,"pattern":"x"}`, `[-A was read as after, -C as before, nib's names for them]`},
		{"grep", `{"pattern":"x","path":"src","-i":true,"output_mode":"count","include":"*.go"}`, `{"glob":"*.go","ignoreCase":true,"mode":"count","paths":"src","pattern":"x"}`,
			"[grep takes paths, a list like [\"src\"]; path was read that way]\n[-i was read as ignoreCase, include as glob, output_mode as mode, nib's names for them]"},
		{"grep", `{"pattern":"x","replacement":""}`, `{"pattern":"x","replace":""}`, `[replacement was read as replace, nib's name for it]`},
		{"grep", `{"pattern":"x","type":"go","-n":true}`, `{"pattern":"x"}`, `[grep takes no -n (rows always carry their line numbers) or type (use glob, like *.go): left out; it takes after, before, `},
		{"find", `{"path":"src","pattern":"*.go"}`, `{"glob":"*.go","paths":"src"}`, "[find takes paths, a list like [\"src\"]; path was read that way]\n[pattern was read as glob, nib's name for it]"},
		{"edit", `{"patch":"x"}`, `{"input":"x"}`, `[patch was read as input, nib's name for it]`},
		{"edit", `{"input":"x","path":"a.txt"}`, `{"input":"x"}`, `[edit takes no path (the patch names its files): left out; it takes input]`},
		{"edit", `{"input":"x","dry_run":false}`, `{"input":"x"}`, `[edit takes no dry_run: left out; it takes input]`},
		{"write", `{"file_path":"a.txt","text":""}`, `{"content":"","path":"a.txt"}`, `[file_path was read as path, text as content, nib's names for them]`},
		{"nibash", `{"command":"ls","run_in_background":true}`, `{"background":true,"command":"ls"}`, `[run_in_background was read as background, nib's name for it]`},
		{"nibash", `{"command":"ls","expect":"all pass"}`, `{"command":"ls"}`, `[nibash takes no expect (no decision model or summarizer is set up to read it): left out; it takes background, `},
	} {
		check(t, tc.tool, tc.sent, tc.read, tc.note)
	}
}

func TestArgumentsThatMeanTwoThingsOrThatACallThatActsLacksAreRefusedByName(t *testing.T) {
	for _, tc := range []struct{ tool, sent, refusal string }{
		{"read", `{"paths":["a.txt","b.txt"],"offset":10}`, "read got offset for 2 paths, and a range belongs to one"},
		{"read", `{"paths":["a.txt:1-5"],"limit":10}`, "a.txt:1-5 has a selector already, so limit cannot be its range"},
		{"read", `{"paths":["a.txt#1A2B"],"limit":10}`, "a.txt#1A2B has a selector already"},
		{"read", `{"paths":"a.txt","limit":10,"end_line":20}`, "read got both a number of lines and a last line (limit, end_line)"},
		{"read", `{"paths":"a.txt","offset":10,"start_line":20}`, "read got offset, start_line, two names for one thing"},
		{"read", `{"paths":"a.txt","path":"b.txt"}`, "read got both paths and path, which differ; paths is its name for it"},
		{"read", `{"file_path":"a.txt","offset":"abc"}`, "offset must be a whole number"},
		{"grep", `{"pattern":"x","before":1,"after":2,"context":3}`, "grep got before, after and context; send before and after alone"},
		{"edit", `{"file_path":"a.txt","old_string":"a","new_string":"b"}`, "edit takes no new_string or old_string, so nothing was changed; it takes input"},
		{"edit", `{"input":"x","dry_run":true}`, "edit takes no dry_run, so nothing was changed; it takes input"},
		{"write", `{"path":"a.txt","content":"x","overwrite":true}`, "write takes no overwrite (give the file's current tag), so nothing was written; it takes append, content, path, tag"},
		{"nibash", `{"command":"ls","cwd":"src"}`, "nibash takes no cwd (begin the command with cd DIR &&), so nothing ran; it takes background, command, description, timeout"},
	} {
		check(t, tc.tool, tc.sent, "", tc.refusal)
	}
}

// check reads the arguments sent for tool and compares what stands for them, "" for a refusal, and how the notes or the refusal begin.
func check(t *testing.T, tool, sent, read, told string) {
	t.Helper()
	args := arguments{}
	if err := json.Unmarshal([]byte(sent), &args); err != nil {
		t.Fatal(err)
	}
	schemas := map[string]string{"read": readSchema, "skim": skimSchema, "grep": grepSchema, "find": findSchema(false), "edit": editSchema, "write": writeSchema, "nibash": nibashSchema(false, "")}
	var notes []string
	err := fit(tool, taken(schemas[tool]), args, &notes)
	got := strings.Join(notes, "\n")
	if err != nil {
		got = err.Error()
	}
	if (err != nil) != (read == "") || !strings.HasPrefix(got, told) {
		t.Errorf("%s %s\n got %s\nwant %s", tool, sent, got, told)
	}
	if err != nil {
		return
	}
	if left, _ := json.Marshal(args); string(left) != read {
		t.Errorf("%s %s\nread as %s\nwant    %s", tool, sent, left, read)
	}
}

func TestACallTellsOfEveryArgumentItDidNotReadAsSent(t *testing.T) {
	directory := resolvedPath(t, t.TempDir())
	file(t, filepath.Join(directory, "a.txt"), numbered(30))
	c := connect(t, Options{Directory: directory, Shell: &fakeShell{}}, nil, nil, false)
	call := func(tool string, arguments map[string]any) *mcp.CallToolResult {
		return c.call(t, &mcp.CallToolParams{Name: tool, Arguments: arguments})
	}
	if got := text(call("read", map[string]any{"paths": []string{"a.txt"}, "offset": 10, "limit": 2})); !strings.HasPrefix(got, `[read takes paths, like ["a.txt:10+2"]; offset, limit were read that way]`) || strings.Contains(got, "\n9:") || !strings.Contains(got, "\n10:") {
		t.Errorf("offset and limit beside paths: %s", got)
	}
	if got := text(call("grep", map[string]any{"pattern": "row 9$|line 9$", "colour": "red"})); !strings.HasPrefix(got, "[grep takes no colour: left out; it takes after, ") {
		t.Errorf("an unknown argument: %s", got)
	}
	if got := call("write", map[string]any{"path": "b.txt", "content": "x", "mode": "0600"}); !got.IsError || !strings.HasPrefix(text(got), "write takes no mode, so nothing was written") {
		t.Errorf("an unknown argument of a call that writes: %s", text(got))
	}
	if got := call("read", map[string]any{"paths": []string{}}); !got.IsError || !strings.HasPrefix(text(got), "read needs paths, a list like") {
		t.Errorf("no paths: %q", text(got))
	}
}
