package setup

import (
	"path/filepath"
	"testing"

	"github.com/11ways/nib/internal/providers"
)

func TestRegistrationsAreInTheOrderClaudeCodeUsesThem(t *testing.T) {
	home, directory := t.TempDir(), t.TempDir()
	env := func(string) string { return "" }
	if got := Registrations(directory, home, env); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	registry := filepath.Join(home, ".claude.json")
	writeFile(t, registry, `{"mcpServers": {"nib": {"command": "nib", "args": ["--provider", "zemble=zemble"], "env": {"NIB_DECIDER": "openrouter", "NIB_DECIDER_KEY": "${KEY}", "NIB_DECIDER_URL": "${URL:-http://localhost/x}"}}},
		"projects": {`+compact(directory)+`: {"mcpServers": {"nib": {"command": "/opt/nib"}}}, "/elsewhere": {"mcpServers": {"nib": {"command": "/other/nib"}}}}}`)
	writeFile(t, filepath.Join(directory, ".mcp.json"), `{"mcpServers": {"nib": {"type": "stdio", "command": "bun", "args": ["main.ts"]}}}`)
	got := Registrations(directory, home, env)
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	equal(t, []any{got[0].Scope, got[0].Command, got[1].Scope, got[1].Command, got[1].File, got[2].Scope, got[2].Command, got[2].Hosts, got[2].File},
		[]any{ScopeLocal, []string{"/opt/nib"}, ScopeProject, []string{"bun", "main.ts"}, filepath.Join(directory, ".mcp.json"), ScopeUser, []string{"nib"}, []providers.Spec{{Name: "zemble", Program: "zemble"}}, registry})
	// The registration's own variables come first, with what they refer to taken from Claude Code's.
	have := func(name string) string {
		return map[string]string{"KEY": "k", "NIB_DECIDER": "fixed", "HOME": "/h"}[name]
	}
	given := got[2].Getenv(have)
	for name, want := range map[string]string{"NIB_DECIDER": "openrouter", "NIB_DECIDER_KEY": "k", "NIB_DECIDER_URL": "http://localhost/x", "HOME": "/h", "NIB_SANDBOX": ""} {
		if value := given(name); value != want {
			t.Errorf("%s is %q, not %q", name, value, want)
		}
	}
	// With a config folder named, Claude Code keeps its file inside it.
	other := t.TempDir()
	writeFile(t, filepath.Join(other, ".claude.json"), `{"mcpServers": {"nib": {"type": "http", "url": "http://x"}}}`)
	if got := Registrations(t.TempDir(), home, func(name string) string { return map[string]string{"CLAUDE_CONFIG_DIR": other}[name] }); len(got) != 0 {
		t.Fatalf("a remote server is no nib of this machine: %+v", got)
	}
}
