package nibash

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/11ways/nib/internal/sh/interp"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/names"
)

// gitEach is the name of nibash's command that runs one git command line in every repository below the shell's directory; no system
// program has it, and one that does wins.
const gitEach = "git-each"

// eachBase is the word git-each replaces in its arguments with each repository's integration branch.
const eachBase = "{base}"

// eachPending is git-each's own option, before git's words: only the repositories that hold pending work (pendingWork) run git.
const eachPending = "--pending"

// eachPlan runs git with args in each repository at and below the shell's directory, in path order, and prints only those whose git
// printed anything, each under a header naming it; through nib's git, so what reaches the model is shaped as git's own output is.
type eachPlan struct {
	args []string
}

// eachWords splits git-each's arguments into whether it asks for pending work only and git's words, which are a short status when
// eachPending comes alone.
func eachWords(args []string) (pending bool, git []string) {
	if len(args) == 0 || args[0] != eachPending {
		return false, args
	}
	if len(args) == 1 {
		return true, []string{"status", "-sb"}
	}
	return true, args[1:]
}

// pendingWork says whether repository holds work its upstream lacks or might: a changed or untracked file, commits ahead of or behind the
// upstream, or no upstream to tell by; true as well when git cannot say.
func pendingWork(inv *invocation, repository string) bool {
	var out bytes.Buffer
	args := []string{"git", "-C", repository, "status", "--porcelain=v2", "--branch"}
	if inv.call.runProgramTo(inv.ctx, args, &out, io.Discard, nil) != nil {
		return true
	}
	level := false
	for line := range strings.Lines(out.String()) {
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "# branch.ab +0 -0":
			level = true
		case line != "" && !strings.HasPrefix(line, "# "):
			return true
		}
	}
	return !level
}

func prepareGitEach(_ string, args []string) (plan, error) {
	if _, err := exec.LookPath(gitEach); err == nil {
		return nil, errForeign
	}
	return &eachPlan{args: args}, nil
}

func (p *eachPlan) run(inv *invocation) int {
	pending, words := eachWords(p.args)
	if len(words) == 0 {
		inv.fail("usage: git-each [%s] GIT-ARGUMENTS... (%s stands for each repository's integration branch; %s runs only where work is pending, alone a short status)", eachPending, eachBase, eachPending)
		return 2
	}
	p = &eachPlan{args: words}
	// git rm and git clean send what they delete to the trash only as nibash's own git runs them, one repository at a time.
	if _, _, subcommand, _, ok := gitArgs(append([]string{"git"}, p.args...)); ok && (subcommand == "rm" || subcommand == "clean") {
		inv.fail("runs no git %s: what it deletes goes to the trash only when it runs in one repository, as git -C REPOSITORY %s", subcommand, subcommand)
		return 2
	}
	repositories, capped, err := engine.Repositories(inv.ctx, inv.dir)
	if err != nil {
		inv.fail("%v", err)
		return 1
	}
	if capped {
		inv.fail("looked for repositories in the first folders below %s only", inv.dir)
	}
	if len(repositories) == 0 {
		inv.fail("no repository at or below %s", inv.dir)
		return 1
	}
	stderr := inv.stderr
	defer func() { inv.stderr = stderr }()
	status := 0
	for _, repository := range repositories {
		if pending && !pendingWork(inv, repository) {
			continue
		}
		// A repository whose git printed one line shows it on its header's line, so a one-line answer per repository reads as a table.
		shown := p.shown(inv, repository)
		inv.out.pending, inv.out.fold = []record{{text: "==> " + shown + " <=="}}, shown
		args, skipped := p.argsFor(inv, repository)
		if skipped != "" {
			if !inv.out.emit(record{text: "[skipped: " + skipped + "]"}) || !inv.out.unfold() {
				break
			}
			continue
		}
		inv.stderr = &headedWriter{out: inv.out, w: stderr}
		if p.runOne(inv, append([]string{"-C", repository}, args...)) != 0 {
			status = 1
		}
		if !inv.out.unfold() || inv.out.stopped || inv.ctx.Err() != nil {
			break
		}
	}
	return status
}

// runOne runs git with args as nib's git would, or as the system git where nib's does not take the form.
func (p *eachPlan) runOne(inv *invocation, args []string) int {
	if g, err := prepareGit("git", args); err == nil {
		return g.run(inv)
	}
	return streamed(inv, append([]string{"git"}, args...), func(line string) record { return record{text: line} })
}

// shown is how the header names repository: relative to the shell's directory, or as nib prints the path when that is shorter.
func (p *eachPlan) shown(inv *invocation, repository string) string {
	relative, err := filepath.Rel(inv.dir, repository)
	if err != nil {
		relative = repository
	}
	relative = filepath.ToSlash(relative)
	if display := inv.call.tools.Display(repository); len(display) < len(relative) {
		return display
	}
	return relative
}

// argsFor are the arguments with {base} replaced by repository's integration branch (baseBranch); skipped says why there is none when
// an argument needs it.
func (p *eachPlan) argsFor(inv *invocation, repository string) (args []string, skipped string) {
	base := ""
	for _, a := range p.args {
		if strings.Contains(a, eachBase) && base == "" {
			if base = baseBranch(inv, repository); base == "" {
				return nil, "no \"base\" in its " + names.ConfigFile + ", no upstream of another name and no origin/HEAD"
			}
		}
		args = append(args, strings.ReplaceAll(a, eachBase, base))
	}
	return args, ""
}

// baseBranch is repository's integration branch: what its nib.json names, else the upstream of its branch when that is another branch
// (a lane tracking the branch it was cut from), else what origin/HEAD points at; "" when it has none.
func baseBranch(inv *invocation, repository string) string {
	if base := names.BaseBranch(repository); base != "" {
		return base
	}
	if base := otherUpstream(inv, repository); base != "" {
		return base
	}
	var out bytes.Buffer
	args := []string{"git", "-C", repository, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"}
	if inv.call.runProgramTo(inv.ctx, args, &out, io.Discard, nil) != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// otherUpstream is the upstream of repository's checked-out branch when it tracks a branch of another name, "" when it tracks its own
// name, none, or one that is gone.
func otherUpstream(inv *invocation, repository string) string {
	var out bytes.Buffer
	format := "--format=%(HEAD)%00%(refname)%00%(upstream:short)%00%(upstream:remoteref)%00%(upstream:track)"
	args := []string{"git", "-C", repository, "for-each-ref", format, "refs/heads/"}
	if inv.call.runProgramTo(inv.ctx, args, &out, io.Discard, nil) != nil {
		return ""
	}
	for line := range strings.Lines(out.String()) {
		fields := strings.Split(strings.TrimRight(line, "\n"), "\x00")
		if len(fields) != 5 || fields[0] != "*" {
			continue
		}
		if fields[2] == "" || fields[3] == fields[1] || fields[4] == "[gone]" {
			return ""
		}
		return fields[2]
	}
	return ""
}

// headedWriter is a command's standard error that sends its output's pending header first, so an error shows under its repository.
type headedWriter struct {
	out *output
	w   io.Writer
	mu  sync.Mutex
}

func (h *headedWriter) Write(b []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.out.flushPending()
	return h.w.Write(b)
}

// asProgram runs a command of nib's that no system program has, git-each or busy, where its output goes neither to the model nor to a nib
// command, as into a file or a real program, which gets git's own lines under git-each's headers; handled is false when a real program of
// that name runs instead.
func (c *call) asProgram(ctx context.Context, args []string) (handled bool, err error) {
	hc := interp.HandlerCtx(ctx)
	if _, err := interp.LookPathDir(hc.Dir, hc.Env, args[0]); err == nil {
		return false, nil
	}
	p, err := commands[args[0]].prepare(args[0], args[1:])
	if err != nil {
		return false, nil
	}
	inv := &invocation{ctx: ctx, call: c, name: args[0], dir: hc.Dir, stderr: hc.Stderr, in: &input{}, out: &output{ctx: ctx, writer: hc.Stdout}}
	if status := p.run(inv); status != 0 {
		return true, interp.ExitStatus(status)
	}
	return true, nil
}
