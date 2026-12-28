package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/fallback"
	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/nibash"
	"github.com/11ways/nib/internal/opencode"
	"github.com/11ways/nib/internal/refusal"
	"github.com/11ways/nib/internal/server"
	"github.com/11ways/nib/internal/setup"
)

// newServer builds the server, with nibash unless NIB_SHELL=0 turns the shell off, whose calls' programs share memory bytes (0: no limit),
// with each Claude Code subagent apart from the main agent where nib's hook files them, with when each Claude Code agent's context was last
// dropped where the hook files that too, and with where each OpenCode session comes from and when it was last compacted found in OpenCode's
// database; choose cuts nibash's long output (nil: the fixed cut), and summarize leads a cut with a checked summary (nil: none).
func newServer(options server.Options, choose decider.Decider, summarize decider.Summarizer, memory, writes int64) *server.Server {
	options.Engine = engine.New()
	if state := names.StateHome(); state != "" {
		options.Engine.Store.Keep(filepath.Join(state, "seen"))
		options.NamesKept = filepath.Join(state, "agents")
	}
	options.RefusalLog = refusal.Default(os.Getenv)
	options.Agent = hookstate.OpenAgents(hookstate.Directory()).Take
	options.Dropped = hookstate.OpenDrops(hookstate.Directory()).Take
	options.Origin = func(session string) (opencode.Origin, bool) {
		return opencode.Of(opencode.Databases(os.Getenv), session)
	}
	options.Compacted = func(session string) (time.Time, bool) {
		return opencode.Compacted(opencode.Databases(os.Getenv), session)
	}
	if os.Getenv("NIB_SHELL") != "0" {
		options.Shell = nibash.New(options.Engine, options.Sandbox).Deciding(choose).Summarizing(summarize).FallingBack(fallback.Default(os.Getenv)).Limiting(memory).Counting(writes).Overseeing()
	}
	return server.New(options)
}

// memoryLimit is what the programs of a nibash call may hold together: NIB_MEMORY's size, nibash's own default when unset, 0 for off.
func memoryLimit(env func(string) string) (int64, error) {
	return sizeOrOff(env, "NIB_MEMORY", "2G", nibash.DefaultMemory)
}

// writesLimit is what a session's programs may write to disk in a day before nib raises an alert: NIB_WRITES's size, nibash's own default when
// unset, 0 for off.
func writesLimit(env func(string) string) (int64, error) {
	return sizeOrOff(env, "NIB_WRITES", "100G", nibash.DefaultWrites)
}

// sizeOrOff is the size the variable name holds, usual when it is unset and 0 for off; like is a size its error gives as an example.
func sizeOrOff(env func(string) string, name, like string, usual int64) (int64, error) {
	value := env(name)
	switch value {
	case "":
		return usual, nil
	case "off":
		return 0, nil
	}
	bytes, err := engine.ParseSize(value)
	if err != nil || bytes == 0 {
		return 0, fmt.Errorf("%s=%s is neither a size like %s nor off", name, value, like)
	}
	return bytes, nil
}

func runSetup(args []string) int { return setup.Main(args) }
