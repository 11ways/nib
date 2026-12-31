package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/hookstate"
)

func TestAnAgentHearsOnceThatTheServerTookAnothersPlace(t *testing.T) {
	directory := resolvedPath(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(directory, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &records{byUse: map[string]hookstate.Agent{}}
	c := connect(t, Options{Directory: directory, Shell: &fakeShell{}, Agent: r.take, Restarted: "the last one was killed"}, nil, nil, false)
	read := func(agent string) string {
		t.Helper()
		return text(c.call(t, r.as(agent, &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"paths": "a.txt", "plain": true, "full": true}})))
	}
	// The user hears of it from the mod, whose poll takes the word from no agent.
	if got := text(c.call(t, &mcp.CallToolParams{Name: "nibash_status"})); got != "alert: the last one was killed" {
		t.Errorf("the status is %q", got)
	}
	subagent := read("a1")
	first, second := read(""), read("")
	if first != "[the last one was killed]\n\n"+second {
		t.Errorf("the main agent's first call gave %q, its second %q", first, second)
	}
	for _, got := range []string{subagent, read("a1")} {
		if strings.Contains(got, "killed") {
			t.Errorf("a subagent was told: %q", got)
		}
	}
}
