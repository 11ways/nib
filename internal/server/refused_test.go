package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/refusal"
)

func TestARefusedCallIsLoggedWithHowTheAgentsNextCallOfTheToolWent(t *testing.T) {
	directory := resolvedPath(t, t.TempDir())
	file(t, filepath.Join(directory, "plan.txt"), numbered(20))
	log := filepath.Join(t.TempDir(), "state", refusal.File)
	r := &records{byUse: map[string]hookstate.Agent{}}
	c := connect(t, Options{Directory: directory, RefusalLog: log, Agent: r.take, Shell: &fakeShell{}}, nil, nil, false)
	call := func(agent, tool string, arguments map[string]any, refused bool) {
		t.Helper()
		if got := c.call(t, r.as(agent, &mcp.CallToolParams{Name: tool, Arguments: arguments})); got.IsError != refused {
			t.Fatalf("%s %v: %s", tool, arguments, text(got))
		}
	}
	logged := func(want int) []refusal.Event {
		t.Helper()
		events, err := refusal.Read(log)
		if err != nil || len(events) != want {
			t.Fatalf("%d events, want %d: %+v %v", len(events), want, events, err)
		}
		return events
	}
	secret := map[string]any{"path": "plan.txt", "content": "a secret"}
	call("", "write", secret, true)
	logged(0)
	// Another agent's calls say nothing of it, nor do the mod's polls; the agent's own of other tools do.
	call("a1", "write", map[string]any{"path": "other.txt", "content": "x"}, false)
	call("", "nibash_status", map[string]any{}, false)
	call("", "read", map[string]any{"paths": []string{"plan.txt"}}, false)
	call("", "grep", map[string]any{"pattern": "row"}, false)
	call("", "write", secret, true)
	first := logged(1)[0]
	if first.Tool != "write" || first.Next != refusal.Refused || len(first.Changed) != 0 || !slices.Equal(first.Between, []string{"read", "grep"}) || first.Subagent || first.Directory != directory || first.Time.IsZero() {
		t.Fatalf("%+v", first)
	}
	if first.Reason != "... already exists; pass the tag from its latest read to overwrite it, or use edit" || first.Form != "content path[path]" {
		t.Fatalf("reason %q form %q", first.Reason, first.Form)
	}
	call("", "write", map[string]any{"path": "new.txt", "content": "a secret"}, false)
	if second := logged(2)[1]; second.Next != refusal.Served || !slices.Equal(second.Changed, []string{"path"}) || len(second.Between) != 0 {
		t.Fatalf("%+v", second)
	}
	// What no call follows is logged as the server closes.
	call("a1", "edit", map[string]any{"patch": "no patch"}, true)
	c.server.Close()
	last := logged(3)[2]
	if last.Tool != "edit" || last.Next != "" || !last.Subagent || !strings.HasPrefix(last.Form, "patch[") {
		t.Fatalf("%+v", last)
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "secret") || strings.Contains(string(data), "plan.txt") {
		t.Fatalf("the log holds the call's data: %s", data)
	}
}

func TestACancelledCallNeitherIsARefusalNorAnswersOne(t *testing.T) {
	log := filepath.Join(t.TempDir(), refusal.File)
	r := &refusals{log: log}
	arguments := []byte(`{"command":"x"}`)
	r.begin("", "nibash", "/w", arguments)(context.Canceled, false)
	r.close()
	if events, _ := refusal.Read(log); len(events) != 0 {
		t.Fatalf("a cancelled call was logged: %+v", events)
	}
	refused := r.begin("", "nibash", "/w", arguments)
	// A call that ran beside the refused one does not follow it.
	beside := r.begin("", "nibash", "/w", arguments)
	refused(os.ErrInvalid, true)
	beside(nil, true)
	r.begin("", "nibash", "/w", arguments)(nil, false)
	r.begin("", "nibash", "/w", arguments)(nil, true)
	if events, _ := refusal.Read(log); len(events) != 1 || events[0].Next != refusal.Served {
		t.Fatalf("%+v", events)
	}
	// An agent that only ever fails does not pile up refusals: each is answered by the next, and parallel ones are bounded.
	var ends []func(error, bool)
	for range openRefusals + 3 {
		ends = append(ends, r.begin("", "edit", "/w", arguments))
	}
	for _, end := range ends {
		end(os.ErrInvalid, true)
	}
	if len(r.open) != openRefusals {
		t.Fatalf("%d refusals wait", len(r.open))
	}
	r.close()
	if events, _ := refusal.Read(log); len(events) != 1+openRefusals+3 {
		t.Fatalf("%d events", len(events))
	}
}
