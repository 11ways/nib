package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/refusal"
)

func TestToolStatsCountReasonsAndHowTheAgentsWentOn(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	event := func(tool, reason, form, next string, changed, between []string, host string) hosted[refusal.Event] {
		return hosted[refusal.Event]{refusal.Event{Time: at, Tool: tool, Reason: reason, Form: form, Next: next, Changed: changed, Between: between}, host}
	}
	moved := "Line ... was never displayed"
	events := []hosted[refusal.Event]{
		event("edit", moved, "input[[path#TAG], PUT N.=N]", refusal.Served, []string{"tags", "lines"}, []string{"read"}, ""),
		event("edit", moved, "input[[path#TAG], PUT N.=N]", refusal.Served, []string{"lines"}, nil, "darkshire"),
		event("edit", moved, "input[[path#TAG], CUT N]", refusal.Refused, nil, nil, ""),
		event("edit", "Range ... is reversed", "input[[path#TAG], PUT N.=N]", "", nil, nil, ""),
		event("write", "... already exists", "content path[path]", refusal.Served, []string{"tag"}, []string{"read"}, ""),
	}
	var out strings.Builder
	reportRefusals(&out, []string{"/state/nib/refusals.jsonl", "darkshire"}, events, 1)
	want := "refusals from /state/nib/refusals.jsonl, darkshire\n5 refusals, " + stamp(at) + " to " + stamp(at) + "\n" +
		"\nedit: 4\n" +
		"      3  Line ... was never displayed  [darkshire, local]\n" +
		"         next call: 2 served, 1 refused, 0 never came; sent again unchanged 1; changed lines 2, tags 1; after read 1\n" +
		"               2  input[[path#TAG], PUT N.=N]\n" +
		"               1  input[[path#TAG], CUT N]\n" +
		"  ... 1 more reasons\n" +
		"\nwrite: 1\n" +
		"      1  ... already exists  [local]\n" +
		"         next call: 1 served, 0 refused, 0 never came; changed tag 1; after read 1\n" +
		"               1  content path[path]\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
	out.Reset()
	reportRefusals(&out, []string{"x"}, nil, 10)
	if out.String() != "refusals from x\nnone recorded\n" {
		t.Errorf("empty: %q", out.String())
	}
}

// Another host is asked over ssh by its own nib, for the events from the same moment on.
func TestToolStatsReadAnotherHostsLogOverSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, refusal.File)
	t.Setenv("NIB_REFUSAL_LOG", log)
	now := time.Now().UTC()
	refusal.Record(log, []refusal.Event{{Time: now.Add(-48 * time.Hour), Tool: "read", Reason: "old", Form: "paths"}, {Time: now, Tool: "read", Reason: "here", Form: "paths"}})
	script := "#!/bin/sh\necho \"$@\" > " + filepath.Join(dir, "asked") + "\necho '{\"time\":\"2026-12-22T00:00:00Z\",\"tool\":\"grep\",\"reason\":\"there\",\"form\":\"pattern\"}'\necho not json\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	status, out := printed(t, func() int { return runStats([]string{"tools", "--since", "1d", "--host", "darkshire"}) })
	if status != 0 || !strings.Contains(out, "2 refusals, ") || !strings.Contains(out, "here  [local]") || !strings.Contains(out, "there  [darkshire]") || strings.Contains(out, "old") {
		t.Fatalf("exit %d\n%s", status, out)
	}
	if asked, _ := os.ReadFile(filepath.Join(dir, "asked")); !strings.Contains(string(asked), "darkshire") || !strings.Contains(string(asked), "exec nib stats tools --json --since ") {
		t.Fatalf("ssh was asked %q", asked)
	}
	if status, out := printed(t, func() int { return runStats([]string{"tools", "--json", "--since=1d"}) }); status != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(out, `"reason":"here"`) {
		t.Fatalf("exit %d\n%s", status, out)
	}
}
