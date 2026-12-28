package server

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/hookstate"
)

const uiNote = "[This project's instructions for folders this call touched, added once. Follow them in all work there as you do the project's own CLAUDE.md, and check what you already changed there against them.]\n\n" +
	"[src/ui/CLAUDE.md] 1 line, plain: the project's instructions for src/ui/\nui rules"

func TestTheInstructionsSayToFollowAFoldersOwn(t *testing.T) {
	for _, options := range []Options{{}, {Shell: &fakeShell{}}} {
		if got := Instructions(options); !strings.Contains(got, "\n"+folderLine+"\n") && !strings.HasSuffix(got, "\n"+folderLine) {
			t.Fatalf("got %s", got)
		}
	}
}

// notesProject is a project whose src/ui has instructions of its own and two files.
func notesProject(t *testing.T) string {
	directory := resolvedPath(t, t.TempDir())
	file(t, filepath.Join(directory, "CLAUDE.md"), "general rules\n")
	file(t, filepath.Join(directory, "src", "ui", "CLAUDE.md"), "ui rules\n")
	file(t, filepath.Join(directory, "src", "ui", "a.txt"), "one\ntwo\n")
	file(t, filepath.Join(directory, "src", "ui", "b.txt"), "one\ntwo\n")
	return directory
}

func TestEachAgentGetsAFoldersInstructionsOnceAndAgainAfterItsContextDrops(t *testing.T) {
	directory := notesProject(t)
	r := &records{byUse: map[string]hookstate.Agent{}}
	d := &drops{known: true}
	c := connect(t, Options{Directory: directory, Agent: r.take, Dropped: d.take}, []string{directory}, nil, false)
	added := func(agent hookstate.Agent, path string) bool {
		return strings.HasSuffix(text(c.call(t, r.by(agent, readCall(path)))), "\n2:two\n\n"+uiNote)
	}
	main, helper := hookstate.Agent{}, hookstate.Agent{ID: "h1", Spawned: true, At: time.Now()}
	if !added(main, "src/ui/a.txt") {
		t.Fatal("the first read there adds them after its own answer")
	}
	if added(main, "src/ui/b.txt") {
		t.Fatal("a second read must not add them again")
	}
	if !added(helper, "src/ui/a.txt") || added(helper, "src/ui/b.txt") {
		t.Fatal("a subagent starts without them and gets them once")
	}
	// A fork starts with the conversation they are in.
	if added(hookstate.Agent{ID: "f1", Spawned: true, Forked: true, At: time.Now()}, "src/ui/b.txt") {
		t.Fatal("a fork has what its parent was shown")
	}
	d.mu.Lock()
	d.dropped = time.Now()
	d.mu.Unlock()
	if !added(main, "src/ui/a.txt") || added(main, "src/ui/b.txt") {
		t.Fatal("after a compaction they come once more")
	}
}

func TestInstructionsAnAgentHoldsOutliveARestart(t *testing.T) {
	directory := notesProject(t)
	state := t.TempDir()
	r := &records{byUse: map[string]hookstate.Agent{}}
	d := &drops{known: true, session: "6d0b-1"}
	read := func() string {
		e := engine.New()
		e.Store.Keep(filepath.Join(state, "seen"))
		c := connect(t, Options{Directory: directory, Agent: r.take, Dropped: d.take, Engine: e}, []string{directory}, nil, false)
		defer c.server.Close()
		return text(c.call(t, r.as("", readCall("src/ui/a.txt"))))
	}
	if got := read(); !strings.HasSuffix(got, uiNote) {
		t.Fatalf("got %s", got)
	}
	if got := read(); strings.Contains(got, "ui rules") {
		t.Fatalf("a restarted server must not add them again: %s", got)
	}
}

func TestARefusedEditCarriesTheInstructionsOfItsFolder(t *testing.T) {
	directory := notesProject(t)
	c := connect(t, Options{Directory: directory}, []string{directory}, nil, false)
	c.call(t, readCall("src/ui/CLAUDE.md"))
	refused := c.call(t, editCall("[src/ui/a.txt#0000]\nPUT 1:\n+ONE"))
	if !refused.IsError || strings.Contains(text(refused), uiNote) {
		t.Fatalf("instructions the agent read itself are not added: %s", text(refused))
	}
	other := connect(t, Options{Directory: directory}, []string{directory}, nil, false)
	refused = other.call(t, editCall("[src/ui/a.txt#0000]\nPUT 1:\n+ONE"))
	if !refused.IsError || !strings.HasSuffix(text(refused), "\n\n"+uiNote) {
		t.Fatalf("got %s", text(refused))
	}
}

func TestCallsSentTogetherAddAFoldersInstructionsOnce(t *testing.T) {
	directory := notesProject(t)
	c := connect(t, Options{Directory: directory}, []string{directory}, nil, false)
	answers := make([]string, 8)
	var wait sync.WaitGroup
	for i := range answers {
		wait.Go(func() { answers[i] = text(c.call(t, readCall("src/ui/a.txt"))) })
	}
	wait.Wait()
	if n := strings.Count(strings.Join(answers, "\n"), "ui rules"); n != 1 {
		t.Fatalf("added %d times", n)
	}
}

func TestAWorktreeSubagentGetsTheInstructionsOfItsWorktreesFolders(t *testing.T) {
	directory := notesProject(t)
	worktree := filepath.Join(directory, ".claude", "worktrees", "agent-w1")
	file(t, filepath.Join(worktree, "CLAUDE.md"), "general rules, changed in the worktree\n")
	file(t, filepath.Join(worktree, "src", "ui", "CLAUDE.md"), "ui rules\n")
	file(t, filepath.Join(worktree, "src", "ui", "a.txt"), "one\ntwo\n")
	r := &records{byUse: map[string]hookstate.Agent{}}
	c := connect(t, Options{Directory: directory, Agent: r.take}, []string{directory}, nil, false)
	got := text(c.call(t, r.by(hookstate.Agent{ID: "w1", Spawned: true, Worktree: worktree}, readCall("src/ui/a.txt"))))
	if !strings.HasSuffix(got, "\n2:two\n\n"+uiNote) || strings.Contains(got, "general rules") {
		t.Fatalf("got %s", got)
	}
}

// Claude Code saves a longer answer to a file and cuts the middle out of a longer error, so instructions that would make one so wait for a call
// with room for them.
func TestInstructionsNeverMakeAnAnswerTooLongForClaudeCodeToShow(t *testing.T) {
	directory := notesProject(t)
	file(t, filepath.Join(directory, "src", "ui", "CLAUDE.md"), strings.Repeat("ui rules\n", 1400))
	file(t, filepath.Join(directory, "src", "ui", "long.txt"), strings.Repeat("a line of a long file\n", 1900))
	c := connect(t, Options{Directory: directory}, []string{directory}, nil, false)
	const named = "[src/ui/CLAUDE.md: the project's instructions for src/ui/, not added as this answer would get too long (1400 lines, 12.3 KiB); read it before you change files there, and follow it]"
	if got := text(c.call(t, readCall("src/ui/long.txt:1-"))); len(got) > answerChars || len(got) < 40_000 || !strings.HasSuffix(got, "\n\n"+named) {
		t.Fatalf("a full read: %d characters, ending %s", len(got), got[max(0, len(got)-300):])
	}
	if got := text(c.call(t, readCall("src/ui/a.txt"))); !strings.Contains(got, "\nui rules\n") {
		t.Fatalf("the next call there has room: %s", got)
	}
	other := connect(t, Options{Directory: directory}, []string{directory}, nil, false)
	if refused := other.call(t, editCall("[src/ui/a.txt#0000]\nPUT 1:\n+ONE")); !refused.IsError || !strings.HasSuffix(text(refused), "\n\n"+named) {
		t.Fatalf("a refusal: %.500s", text(refused))
	}
	if got := text(other.call(t, readCall("src/ui/a.txt"))); !strings.Contains(got, "\nui rules\n") {
		t.Fatalf("after the refusal: %s", got)
	}
}
