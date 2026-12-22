package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/hookstate"
)

// Claude Code starts nib hook twice for every tool call, so it must have answered before the packages it never uses are set up: the runtime
// tells the order. The test binary links what nib does.
func TestTheHookAnswersBeforeTheRestOfNibStarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook asks the server through package net there")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := t.TempDir()
	if err := os.Chmod(run, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "hook")
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1", "XDG_RUNTIME_DIR="+run)
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"mcp__nib__read","tool_use_id":"toolu_1","agent_id":"a1"}`)
	var trace strings.Builder
	cmd.Stderr = &trace
	out, err := cmd.Output()
	if err != nil || len(out) != 0 {
		t.Fatalf("nib hook printed %q: %v", out, err)
	}
	if got := hookstate.OpenAgents(filepath.Join(run, "nib-hook")).Take("toolu_1"); got.ID != "a1" {
		t.Fatalf("the hook filed %+v", got)
	}
	if !strings.Contains(trace.String(), "init runtime ") {
		t.Fatalf("no trace: %q", trace.String())
	}
	for _, line := range strings.Split(trace.String(), "\n") {
		words := strings.Fields(line)
		if len(words) < 2 || words[0] != "init" {
			continue
		}
		for _, late := range []string{"net", "net/http", "github.com/odvcencio/", "github.com/11ways/nib/internal/engine", "github.com/11ways/nib/internal/syntax", "github.com/11ways/nib/internal/server", "github.com/11ways/nib/internal/nibash", "modernc.org/sqlite"} {
			if words[1] == late || strings.HasSuffix(late, "/") && strings.HasPrefix(words[1], late+"gotreesitter/grammars/") {
				t.Errorf("%s was set up before the hook answered", words[1])
			}
		}
	}
}
